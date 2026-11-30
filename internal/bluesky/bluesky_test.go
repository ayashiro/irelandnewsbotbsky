package bluesky

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExtractHashtagFacetsUTF8Offsets(t *testing.T) {
	text := "🇮🇪 ニュース\n\n#アイルランドニュース #アイルランド"
	facets := ExtractHashtagFacets(text)
	if len(facets) != 2 {
		t.Fatalf("expected 2 facets, got %d", len(facets))
	}
	for i, wantTag := range []string{"アイルランドニュース", "アイルランド"} {
		f := facets[i]
		gotSlice := text[f.Index.ByteStart:f.Index.ByteEnd]
		if gotSlice != "#"+wantTag {
			t.Errorf("facet %d slice = %q, want %q", i, gotSlice, "#"+wantTag)
		}
		if f.Features[0].Tag != wantTag {
			t.Errorf("facet %d tag = %q, want %q", i, f.Features[0].Tag, wantTag)
		}
	}
}

func TestLoginUploadBlobAndPostWithExternal(t *testing.T) {
	var gotAuth string
	var gotBlobContentType string
	var gotBlobBytes []byte
	var gotRecord createRecordRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xrpc/com.atproto.server.createSession":
			_ = json.NewEncoder(w).Encode(Session{
				DID:       "did:plc:example123",
				Handle:    "bot.bsky.social",
				AccessJWT: "jwt-token",
			})
		case "/xrpc/com.atproto.repo.uploadBlob":
			gotBlobContentType = r.Header.Get("Content-Type")
			gotBlobBytes, _ = io.ReadAll(r.Body)
			_ = json.NewEncoder(w).Encode(uploadBlobResponse{
				Blob: BlobRef{
					Type:     "blob",
					Ref:      BlobLink{Link: "bafkreithumb123"},
					MimeType: gotBlobContentType,
					Size:     len(gotBlobBytes),
				},
			})
		case "/xrpc/com.atproto.repo.createRecord":
			gotAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&gotRecord)
			_ = json.NewEncoder(w).Encode(CreateRecordResponse{
				URI: "at://did:plc:example123/app.bsky.feed.post/abc",
				CID: "bafy123",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	sess, err := c.Login(context.Background(), "@bot.bsky.social", "xxxx-xxxx-xxxx-xxxx")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}

	blob, err := c.UploadBlob(context.Background(), sess, []byte("fake-jpeg-data"), "image/jpeg")
	if err != nil {
		t.Fatalf("UploadBlob failed: %v", err)
	}
	if gotBlobContentType != "image/jpeg" {
		t.Errorf("upload Content-Type = %q, want image/jpeg", gotBlobContentType)
	}
	if blob.Ref.Link != "bafkreithumb123" {
		t.Errorf("unexpected blob CID: %q", blob.Ref.Link)
	}

	card := &ExternalCard{
		URI:         "https://www.rte.ie/news/dublin/1",
		Title:       "Dublin Transport Update",
		Description: "New bus corridor announced.",
		Thumb:       blob,
	}
	res, err := c.PostWithExternal(context.Background(), sess, "テスト要約です。\n\n#アイルランド", []string{"ja"}, card)
	if err != nil {
		t.Fatalf("PostWithExternal failed: %v", err)
	}
	if gotAuth != "Bearer jwt-token" {
		t.Errorf("unexpected Authorization header: %q", gotAuth)
	}
	if gotRecord.Repo != "did:plc:example123" {
		t.Errorf("unexpected repo: %q", gotRecord.Repo)
	}
	if len(gotRecord.Record.Facets) != 1 {
		t.Errorf("expected 1 facet, got %d", len(gotRecord.Record.Facets))
	}
	if gotRecord.Record.Embed == nil {
		t.Fatal("expected external embed in record")
	}
	if gotRecord.Record.Embed.Type != "app.bsky.embed.external" {
		t.Errorf("embed $type = %q", gotRecord.Record.Embed.Type)
	}
	if gotRecord.Record.Embed.External.URI != card.URI {
		t.Errorf("embed URI = %q, want %q", gotRecord.Record.Embed.External.URI, card.URI)
	}
	if gotRecord.Record.Embed.External.Thumb == nil || gotRecord.Record.Embed.External.Thumb.Ref.Link != "bafkreithumb123" {
		t.Errorf("unexpected embed thumb: %+v", gotRecord.Record.Embed.External.Thumb)
	}
	if res.URI == "" {
		t.Errorf("expected non-empty URI")
	}
}

func TestPostValidationLimits(t *testing.T) {
	c := NewClient("https://example.invalid")
	sess := &Session{DID: "did:plc:1", AccessJWT: "token"}

	tooLong := strings.Repeat("あ", MaxPostGraphemes+1)
	if _, err := c.Post(context.Background(), sess, tooLong, []string{"ja"}); err == nil {
		t.Fatal("expected error when post exceeds grapheme limit")
	}

	if _, err := c.PostWithExternal(context.Background(), sess, "ok", []string{"ja"}, &ExternalCard{}); err == nil {
		t.Fatal("expected error when external card URI is empty")
	}

	oversized := make([]byte, MaxThumbBytes+1)
	if _, err := c.UploadBlob(context.Background(), sess, oversized, "image/jpeg"); err == nil {
		t.Fatal("expected error when blob exceeds MaxThumbBytes")
	}
}
