// Package ogp fetches Open Graph metadata and thumbnail images for Bluesky external link cards.
package ogp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	defaultUserAgent      = "IrelandNewsBot/1.0 (+https://bsky.app)"
	maxHTMLBytes          = 1 * 1024 * 1024
	maxImageDownloadBytes = 5 * 1024 * 1024
)

// Metadata holds Open Graph / HTML metadata extracted from an article page.
type Metadata struct {
	URL         string
	Title       string
	Description string
	ImageURL    string
}

// Image holds a downloaded (and optionally resized/compressed) thumbnail image.
type Image struct {
	Data     []byte
	MimeType string
}

// Fetcher retrieves Open Graph metadata and thumbnail images over HTTP.
type Fetcher struct {
	Client    *http.Client
	UserAgent string
}

// NewFetcher constructs a Fetcher with sensible HTTP timeouts.
func NewFetcher() *Fetcher {
	return &Fetcher{
		Client:    &http.Client{Timeout: 10 * time.Second},
		UserAgent: defaultUserAgent,
	}
}

// FetchMetadata downloads the page at rawURL and extracts OGP/meta tags.
func (f *Fetcher) FetchMetadata(ctx context.Context, rawURL string) (Metadata, error) {
	parsedURL, err := validateHTTPURL(rawURL)
	if err != nil {
		return Metadata{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return Metadata{}, fmt.Errorf("build OGP request: %w", err)
	}
	req.Header.Set("User-Agent", f.userAgent())
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")

	resp, err := f.httpClient().Do(req)
	if err != nil {
		return Metadata{}, fmt.Errorf("fetch page for OGP: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Metadata{}, fmt.Errorf("fetch page for OGP: HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTMLBytes))
	if err != nil {
		return Metadata{}, fmt.Errorf("read page body for OGP: %w", err)
	}

	baseURL := parsedURL
	if resp.Request != nil && resp.Request.URL != nil {
		baseURL = resp.Request.URL
	}

	return ParseHTML(string(body), baseURL), nil
}

// FetchImage downloads imageURL and ensures the payload fits within maxBytes.
// Images larger than maxBytes are resized/re-encoded as JPEG when possible.
func (f *Fetcher) FetchImage(ctx context.Context, imageURL string, maxBytes int) (Image, error) {
	parsedURL, err := validateHTTPURL(imageURL)
	if err != nil {
		return Image{}, err
	}
	if maxBytes <= 0 {
		return Image{}, errors.New("maxBytes must be positive")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return Image{}, fmt.Errorf("build image request: %w", err)
	}
	req.Header.Set("User-Agent", f.userAgent())
	req.Header.Set("Accept", "image/jpeg,image/png,image/webp,image/gif;q=0.8,*/*;q=0.5")

	resp, err := f.httpClient().Do(req)
	if err != nil {
		return Image{}, fmt.Errorf("fetch thumbnail image: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Image{}, fmt.Errorf("fetch thumbnail image: HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxImageDownloadBytes+1))
	if err != nil {
		return Image{}, fmt.Errorf("read thumbnail image: %w", err)
	}
	if len(raw) == 0 {
		return Image{}, errors.New("thumbnail image is empty")
	}
	if len(raw) > maxImageDownloadBytes {
		return Image{}, fmt.Errorf("thumbnail image exceeds download limit (%d bytes)", maxImageDownloadBytes)
	}

	mimeType := detectAllowedImageMIME(raw, resp.Header.Get("Content-Type"))
	if mimeType == "" {
		return Image{}, fmt.Errorf("unsupported thumbnail content type: %q", resp.Header.Get("Content-Type"))
	}

	if len(raw) <= maxBytes {
		return Image{Data: raw, MimeType: mimeType}, nil
	}

	compressed, err := compressImageToJPEG(raw, maxBytes)
	if err != nil {
		return Image{}, fmt.Errorf("compress oversized thumbnail (%d > %d bytes): %w", len(raw), maxBytes, err)
	}
	return Image{Data: compressed, MimeType: "image/jpeg"}, nil
}

var (
	metaTagRe  = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	attrRe     = regexp.MustCompile(`(?is)([a-zA-Z_:][-a-zA-Z0-9_:.]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
	titleTagRe = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)</title>`)
	spaceRe    = regexp.MustCompile(`\s+`)
)

// ParseHTML extracts Open Graph metadata (with Twitter/HTML fallbacks) from an HTML document.
func ParseHTML(doc string, baseURL *url.URL) Metadata {
	values := make(map[string]string)

	for _, tag := range metaTagRe.FindAllString(doc, -1) {
		attrs := parseAttributes(tag)
		key := strings.ToLower(strings.TrimSpace(attrs["property"]))
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(attrs["name"]))
		}
		content := normalizeText(attrs["content"])
		if key == "" || content == "" {
			continue
		}
		if _, exists := values[key]; !exists {
			values[key] = content
		}
	}

	title := firstNonEmpty(values["og:title"], values["twitter:title"])
	if title == "" {
		if m := titleTagRe.FindStringSubmatch(doc); len(m) > 1 {
			title = normalizeText(m[1])
		}
	}

	desc := firstNonEmpty(values["og:description"], values["twitter:description"], values["description"])
	imgURL := firstNonEmpty(values["og:image"], values["og:image:secure_url"], values["twitter:image"])
	if imgURL != "" && baseURL != nil {
		if resolved, err := baseURL.Parse(imgURL); err == nil {
			imgURL = resolved.String()
		}
	}

	pageURL := ""
	if baseURL != nil {
		pageURL = baseURL.String()
	}

	return Metadata{
		URL:         pageURL,
		Title:       title,
		Description: desc,
		ImageURL:    imgURL,
	}
}

func (f *Fetcher) httpClient() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (f *Fetcher) userAgent() string {
	if strings.TrimSpace(f.UserAgent) != "" {
		return f.UserAgent
	}
	return defaultUserAgent
}

func validateHTTPURL(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("empty URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %w", rawURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("unsupported URL %q", rawURL)
	}
	return u, nil
}

func parseAttributes(tag string) map[string]string {
	matches := attrRe.FindAllStringSubmatch(tag, -1)
	attrs := make(map[string]string, len(matches))
	for _, m := range matches {
		name := strings.ToLower(m[1])
		val := m[2]
		if val == "" {
			val = m[3]
		}
		if val == "" {
			val = m[4]
		}
		attrs[name] = val
	}
	return attrs
}

func normalizeText(s string) string {
	unescaped := html.UnescapeString(s)
	return strings.TrimSpace(spaceRe.ReplaceAllString(unescaped, " "))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func detectAllowedImageMIME(data []byte, headerContentType string) string {
	detected := http.DetectContentType(data)
	for _, candidate := range []string{detected, strings.Split(headerContentType, ";")[0]} {
		switch strings.ToLower(strings.TrimSpace(candidate)) {
		case "image/jpeg", "image/jpg":
			return "image/jpeg"
		case "image/png":
			return "image/png"
		case "image/gif":
			return "image/gif"
		case "image/webp":
			return "image/webp"
		}
	}
	return ""
}

func compressImageToJPEG(raw []byte, maxBytes int) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}

	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, errors.New("invalid image dimensions")
	}

	// Progressively reduce dimensions and JPEG quality until the payload fits under maxBytes.
	scales := []float64{1.0, 0.75, 0.5, 0.35, 0.25}
	qualities := []int{82, 68, 55}

	var buf bytes.Buffer
	for _, scale := range scales {
		img := src
		if scale < 1.0 {
			nw := max(1, int(float64(w)*scale))
			nh := max(1, int(float64(h)*scale))
			img = downscaleNearest(src, nw, nh)
		}
		for _, q := range qualities {
			buf.Reset()
			if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
				return nil, fmt.Errorf("encode jpeg: %w", err)
			}
			if buf.Len() <= maxBytes {
				out := make([]byte, buf.Len())
				copy(out, buf.Bytes())
				return out, nil
			}
		}
	}
	return nil, fmt.Errorf("image still exceeds %d bytes after compression", maxBytes)
}

func downscaleNearest(src image.Image, dstW, dstH int) image.Image {
	srcBounds := src.Bounds()
	srcW := srcBounds.Dx()
	srcH := srcBounds.Dy()

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.Draw(dst, dst.Bounds(), image.Black, image.Point{}, draw.Src)

	for y := 0; y < dstH; y++ {
		sy := srcBounds.Min.Y + y*srcH/dstH
		for x := 0; x < dstW; x++ {
			sx := srcBounds.Min.X + x*srcW/dstW
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}
