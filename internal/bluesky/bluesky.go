// Package bluesky implements a minimal AT Protocol client for posting to Bluesky.
package bluesky

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/rivo/uniseg"
)

const (
	// MaxPostGraphemes is Bluesky's maximum allowed grapheme cluster count per post.
	MaxPostGraphemes = 300
	// MaxPostBytes is Bluesky's maximum allowed UTF-8 byte length per post.
	MaxPostBytes = 3000
	// MaxThumbBytes is the maximum blob size allowed for app.bsky.embed.external thumbnails.
	MaxThumbBytes = 1_000_000
)

// Client posts updates to Bluesky via the AT Protocol HTTP API.
type Client struct {
	PDSHost    string
	HTTPClient *http.Client
}

// NewClient creates a Bluesky client targeting the specified PDS host (e.g. https://bsky.social).
func NewClient(pdsHost string) *Client {
	return &Client{
		PDSHost:    strings.TrimRight(pdsHost, "/"),
		HTTPClient: &http.Client{Timeout: 20 * time.Second},
	}
}

type createSessionRequest struct {
	Identifier string `json:"identifier"`
	Password   string `json:"password"`
}

// Session holds authenticated AT Protocol credentials for a Bluesky account.
type Session struct {
	DID        string `json:"did"`
	Handle     string `json:"handle"`
	AccessJWT  string `json:"accessJwt"`
	RefreshJWT string `json:"refreshJwt"`
}

// BlobLink holds the CID link inside an AT Protocol blob reference.
type BlobLink struct {
	Link string `json:"$link"`
}

// BlobRef represents an uploaded blob returned by com.atproto.repo.uploadBlob.
type BlobRef struct {
	Type     string   `json:"$type"`
	Ref      BlobLink `json:"ref"`
	MimeType string   `json:"mimeType"`
	Size     int      `json:"size"`
}

type uploadBlobResponse struct {
	Blob BlobRef `json:"blob"`
}

// ExternalCard holds metadata for a Bluesky external link preview card.
type ExternalCard struct {
	URI         string   `json:"uri"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Thumb       *BlobRef `json:"thumb,omitempty"`
}

// ExternalEmbed wraps an ExternalCard in the app.bsky.embed.external union shape.
type ExternalEmbed struct {
	Type     string       `json:"$type"`
	External ExternalCard `json:"external"`
}

type createRecordRequest struct {
	Repo       string     `json:"repo"`
	Collection string     `json:"collection"`
	Record     postRecord `json:"record"`
}

type postRecord struct {
	Type      string         `json:"$type"`
	Text      string         `json:"text"`
	CreatedAt string         `json:"createdAt"`
	Langs     []string       `json:"langs,omitempty"`
	Facets    []Facet        `json:"facets,omitempty"`
	Embed     *ExternalEmbed `json:"embed,omitempty"`
}

// Facet represents an AT Protocol RichText facet with UTF-8 byte offsets.
type Facet struct {
	Index    ByteSlice `json:"index"`
	Features []Feature `json:"features"`
}

// ByteSlice specifies a UTF-8 byte range [ByteStart, ByteEnd) in post text.
type ByteSlice struct {
	ByteStart int `json:"byteStart"`
	ByteEnd   int `json:"byteEnd"`
}

// Feature describes the semantic annotation applied to a Facet byte range.
type Feature struct {
	Type string `json:"$type"`
	Tag  string `json:"tag,omitempty"`
	URI  string `json:"uri,omitempty"`
}

// CreateRecordResponse holds the AT URI and CID returned when a record is created.
type CreateRecordResponse struct {
	URI string `json:"uri"`
	CID string `json:"cid"`
}

// Login authenticates with a Bluesky handle and App Password.
func (c *Client) Login(ctx context.Context, handle, appPassword string) (*Session, error) {
	payload, err := json.Marshal(createSessionRequest{
		Identifier: strings.TrimPrefix(strings.TrimSpace(handle), "@"),
		Password:   appPassword,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal createSession request: %w", err)
	}

	body, err := c.doRequest(ctx, http.MethodPost, "/xrpc/com.atproto.server.createSession", "application/json", "", payload)
	if err != nil {
		return nil, fmt.Errorf("bluesky login: %w", err)
	}

	var sess Session
	if err := json.Unmarshal(body, &sess); err != nil {
		return nil, fmt.Errorf("decode createSession response: %w", err)
	}
	return &sess, nil
}

// UploadBlob uploads a binary asset (such as a link card thumbnail) to the PDS.
func (c *Client) UploadBlob(ctx context.Context, sess *Session, data []byte, mimeType string) (*BlobRef, error) {
	if sess == nil || sess.AccessJWT == "" {
		return nil, errors.New("bluesky session is required")
	}
	if len(data) == 0 {
		return nil, errors.New("blob data is empty")
	}
	if len(data) > MaxThumbBytes {
		return nil, fmt.Errorf("blob exceeds Bluesky limit (%d > %d bytes)", len(data), MaxThumbBytes)
	}
	if strings.TrimSpace(mimeType) == "" {
		return nil, errors.New("blob mimeType is required")
	}

	body, err := c.doRequest(ctx, http.MethodPost, "/xrpc/com.atproto.repo.uploadBlob", mimeType, sess.AccessJWT, data)
	if err != nil {
		return nil, fmt.Errorf("bluesky uploadBlob: %w", err)
	}

	var out uploadBlobResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode uploadBlob response: %w", err)
	}
	if out.Blob.Ref.Link == "" {
		return nil, errors.New("uploadBlob returned empty blob reference")
	}
	if out.Blob.Type == "" {
		out.Blob.Type = "blob"
	}
	return &out.Blob, nil
}

// Post publishes a text post (automatically attaching hashtag facets).
func (c *Client) Post(ctx context.Context, sess *Session, text string, langs []string) (*CreateRecordResponse, error) {
	return c.PostWithExternal(ctx, sess, text, langs, nil)
}

// PostWithExternal publishes a text post with an optional external link preview card.
func (c *Client) PostWithExternal(ctx context.Context, sess *Session, text string, langs []string, external *ExternalCard) (*CreateRecordResponse, error) {
	if sess == nil || sess.DID == "" || sess.AccessJWT == "" {
		return nil, errors.New("bluesky session is required")
	}
	if count := uniseg.GraphemeClusterCount(text); count > MaxPostGraphemes {
		return nil, fmt.Errorf("post text exceeds Bluesky limit (%d > %d graphemes)", count, MaxPostGraphemes)
	}
	if byteLen := len(text); byteLen > MaxPostBytes {
		return nil, fmt.Errorf("post text exceeds Bluesky byte limit (%d > %d bytes)", byteLen, MaxPostBytes)
	}

	var embed *ExternalEmbed
	if external != nil {
		if strings.TrimSpace(external.URI) == "" {
			return nil, errors.New("external card URI is required")
		}
		embed = &ExternalEmbed{
			Type: "app.bsky.embed.external",
			External: ExternalCard{
				URI:         strings.TrimSpace(external.URI),
				Title:       strings.TrimSpace(external.Title),
				Description: strings.TrimSpace(external.Description),
				Thumb:       external.Thumb,
			},
		}
	}

	rec := createRecordRequest{
		Repo:       sess.DID,
		Collection: "app.bsky.feed.post",
		Record: postRecord{
			Type:      "app.bsky.feed.post",
			Text:      text,
			CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
			Langs:     langs,
			Facets:    ExtractHashtagFacets(text),
			Embed:     embed,
		},
	}

	payload, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("marshal createRecord request: %w", err)
	}

	body, err := c.doRequest(ctx, http.MethodPost, "/xrpc/com.atproto.repo.createRecord", "application/json", sess.AccessJWT, payload)
	if err != nil {
		return nil, fmt.Errorf("bluesky post: %w", err)
	}

	var out CreateRecordResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode createRecord response: %w", err)
	}
	return &out, nil
}

func (c *Client) doRequest(ctx context.Context, method, path, contentType, bearerToken string, payload []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.PDSHost+path, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build request %s: %w", path, err)
	}
	req.Header.Set("Content-Type", contentType)
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}

	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request %s failed: %w", path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return nil, fmt.Errorf("read response %s: %w", path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

var hashtagRe = regexp.MustCompile(`(^|[\s　])(#[^\s　#]+)`)

// ExtractHashtagFacets finds #hashtags in text and returns AT Protocol facets
// with exact UTF-8 byte offsets.
func ExtractHashtagFacets(text string) []Facet {
	matches := hashtagRe.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return nil
	}
	facets := make([]Facet, 0, len(matches))
	for _, m := range matches {
		// Group 2 is the "#tag" portion.
		start, end := m[4], m[5]
		raw := text[start:end]
		trimmed := strings.TrimRight(raw, ".,!?;:、。！？）」】")
		if len(trimmed) <= 1 {
			continue
		}
		end = start + len(trimmed)
		tag := strings.TrimPrefix(trimmed, "#")
		facets = append(facets, Facet{
			Index: ByteSlice{
				ByteStart: start,
				ByteEnd:   end,
			},
			Features: []Feature{
				{
					Type: "app.bsky.richtext.facet#tag",
					Tag:  tag,
				},
			},
		})
	}
	return facets
}
