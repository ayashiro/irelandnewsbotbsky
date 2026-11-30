package ogp

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestParseHTMLOpenGraphAndRelativeImage(t *testing.T) {
	doc := `<!doctype html>
<html>
<head>
  <title>Fallback Title</title>
  <meta content="Dublin Bus &amp; Luas Update" property="og:title">
  <meta property="og:description" content="New timetable starts Monday.">
  <meta property="og:image" content="/images/hero.jpg">
</head>
<body></body>
</html>`

	baseURL, _ := url.Parse("https://www.rte.ie/news/dublin/2026/article")
	meta := ParseHTML(doc, baseURL)

	if meta.Title != "Dublin Bus & Luas Update" {
		t.Errorf("Title = %q", meta.Title)
	}
	if meta.Description != "New timetable starts Monday." {
		t.Errorf("Description = %q", meta.Description)
	}
	if meta.ImageURL != "https://www.rte.ie/images/hero.jpg" {
		t.Errorf("ImageURL = %q", meta.ImageURL)
	}
}

func TestParseHTMLFallbacks(t *testing.T) {
	doc := `<html><head>
		<title>  Simple   Headline  </title>
		<meta name="description" content="Plain description">
		<meta name="twitter:image" content="https://cdn.example.ie/pic.png">
	</head></html>`

	meta := ParseHTML(doc, nil)
	if meta.Title != "Simple Headline" {
		t.Errorf("Title = %q", meta.Title)
	}
	if meta.Description != "Plain description" {
		t.Errorf("Description = %q", meta.Description)
	}
	if meta.ImageURL != "https://cdn.example.ie/pic.png" {
		t.Errorf("ImageURL = %q", meta.ImageURL)
	}
}

func TestFetchMetadataAndImage(t *testing.T) {
	smallPNG := makeNoisyPNG(t, 64, 64)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/article":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><head>
				<meta property="og:title" content="Weather Warning Issued">
				<meta property="og:description" content="Status Yellow rain warning for Dublin.">
				<meta property="og:image" content="/thumb.png">
			</head></html>`))
		case "/thumb.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(smallPNG)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := NewFetcher()
	meta, err := f.FetchMetadata(context.Background(), srv.URL+"/article")
	if err != nil {
		t.Fatalf("FetchMetadata failed: %v", err)
	}
	if meta.Title != "Weather Warning Issued" {
		t.Errorf("unexpected Title: %q", meta.Title)
	}
	if meta.ImageURL != srv.URL+"/thumb.png" {
		t.Errorf("unexpected ImageURL: %q", meta.ImageURL)
	}

	img, err := f.FetchImage(context.Background(), meta.ImageURL, 1_000_000)
	if err != nil {
		t.Fatalf("FetchImage failed: %v", err)
	}
	if img.MimeType != "image/png" {
		t.Errorf("MimeType = %q, want image/png", img.MimeType)
	}
	if len(img.Data) == 0 {
		t.Errorf("expected non-empty image bytes")
	}
}

func TestFetchImageCompressesOversizedPNG(t *testing.T) {
	largePNG := makeNoisyPNG(t, 400, 400)
	if len(largePNG) <= 50_000 {
		t.Fatalf("expected test PNG > 50KB, got %d bytes", len(largePNG))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(largePNG)
	}))
	defer srv.Close()

	f := NewFetcher()
	img, err := f.FetchImage(context.Background(), srv.URL+"/big.png", 50_000)
	if err != nil {
		t.Fatalf("FetchImage compression failed: %v", err)
	}
	if img.MimeType != "image/jpeg" {
		t.Errorf("expected compressed MimeType image/jpeg, got %q", img.MimeType)
	}
	if len(img.Data) > 50_000 {
		t.Errorf("compressed size %d exceeds maxBytes 50000", len(img.Data))
	}
}

func TestFetchImageRejectsNonImage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>not an image</html>"))
	}))
	defer srv.Close()

	f := NewFetcher()
	if _, err := f.FetchImage(context.Background(), srv.URL+"/page", 100_000); err == nil {
		t.Fatal("expected error for HTML response when fetching image")
	}
}

func makeNoisyPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	rng := rand.New(rand.NewSource(42))
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(rng.Intn(256)),
				G: uint8(rng.Intn(256)),
				B: uint8(rng.Intn(256)),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}
