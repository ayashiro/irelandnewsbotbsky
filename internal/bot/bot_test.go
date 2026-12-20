package bot

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"news_bot/internal/bluesky"
	"news_bot/internal/config"
	"news_bot/internal/firestore"
	"news_bot/internal/llm"
	"news_bot/internal/ogp"
	"news_bot/internal/rss"
)

type fakeEditionReader struct {
	edition *firestore.Edition
	err     error
	gotID   string
}

func (f *fakeEditionReader) GetEdition(_ context.Context, editionID string) (*firestore.Edition, error) {
	f.gotID = editionID
	return f.edition, f.err
}

type fakeFetcher struct {
	articles []rss.Article
	err      error
}

func (f *fakeFetcher) FetchAll(_ context.Context, _ []string, _ time.Time) ([]rss.Article, error) {
	return f.articles, f.err
}

type fakeSummarizer struct {
	posts      []llm.NewsPost
	err        error
	gotMin     int
	gotMax     int
	gotHashTag string
}

func (f *fakeSummarizer) SummarizeArticles(_ context.Context, _ []rss.Article, _ time.Time, hashtags string, minItems, maxItems int) ([]llm.NewsPost, error) {
	f.gotMin = minItems
	f.gotMax = maxItems
	f.gotHashTag = hashtags
	return f.posts, f.err
}

type fakeOGP struct {
	metaByURL  map[string]ogp.Metadata
	metaErrURL map[string]error
	imgByURL   map[string]ogp.Image
	imgErrURL  map[string]error
}

func (f *fakeOGP) FetchMetadata(_ context.Context, rawURL string) (ogp.Metadata, error) {
	if err, ok := f.metaErrURL[rawURL]; ok {
		return ogp.Metadata{}, err
	}
	return f.metaByURL[rawURL], nil
}

func (f *fakeOGP) FetchImage(_ context.Context, imageURL string, _ int) (ogp.Image, error) {
	if err, ok := f.imgErrURL[imageURL]; ok {
		return ogp.Image{}, err
	}
	return f.imgByURL[imageURL], nil
}

type recordedPost struct {
	text string
	card *bluesky.ExternalCard
}

type fakeBluesky struct {
	loginCalls  int
	uploadCalls int
	posts       []recordedPost
	failOnIndex int // 1-based; 0 means never fail
}

func (f *fakeBluesky) Login(_ context.Context, _, _ string) (*bluesky.Session, error) {
	f.loginCalls++
	return &bluesky.Session{DID: "did:plc:test", AccessJWT: "token"}, nil
}

func (f *fakeBluesky) UploadBlob(_ context.Context, _ *bluesky.Session, data []byte, mimeType string) (*bluesky.BlobRef, error) {
	f.uploadCalls++
	return &bluesky.BlobRef{
		Type:     "blob",
		Ref:      bluesky.BlobLink{Link: "bafkreitest"},
		MimeType: mimeType,
		Size:     len(data),
	}, nil
}

func (f *fakeBluesky) PostWithExternal(_ context.Context, _ *bluesky.Session, text string, _ []string, external *bluesky.ExternalCard) (*bluesky.CreateRecordResponse, error) {
	idx := len(f.posts) + 1
	if f.failOnIndex > 0 && idx == f.failOnIndex {
		return nil, errors.New("simulated post failure")
	}
	f.posts = append(f.posts, recordedPost{text: text, card: external})
	return &bluesky.CreateRecordResponse{URI: "at://did:plc:test/app.bsky.feed.post/1", CID: "bafy1"}, nil
}

func testConfig(dryRun bool) *config.Config {
	return &config.Config{
		DataSource:         "rss",
		LLMProvider:        "claude",
		BlueskyHandle:      "bot.bsky.social",
		BlueskyAppPassword: "app-password",
		RSSFeeds:           []string{"https://example.ie/rss"},
		MinNewsItems:       5,
		MaxNewsItems:       8,
		Timezone:           "UTC",
		Location:           time.UTC,
		Hashtags:           "#アイルランドニュース",
		DryRun:             dryRun,
	}
}

func TestRunnerDryRunDoesNotPostToBluesky(t *testing.T) {
	articles := []rss.Article{
		{Source: "RTÉ Ireland", Title: "Headline 1", Description: "RSS Desc 1", Link: "https://example.ie/1"},
		{Source: "RTÉ Dublin", Title: "Headline 2", Description: "RSS Desc 2", Link: "https://example.ie/2"},
	}
	sum := &fakeSummarizer{
		posts: []llm.NewsPost{
			{Article: articles[0], Text: "要約1\n\n#アイルランドニュース"},
			{Article: articles[1], Text: "要約2\n\n#アイルランドニュース"},
		},
	}
	ogpFetcher := &fakeOGP{
		metaByURL: map[string]ogp.Metadata{
			"https://example.ie/1": {Title: "OG Title 1", Description: "OG Desc 1", ImageURL: "https://example.ie/1.jpg"},
		},
		metaErrURL: map[string]error{
			"https://example.ie/2": errors.New("timeout"),
		},
	}
	bsky := &fakeBluesky{}
	var buf bytes.Buffer

	runner := &Runner{
		Fetcher:    &fakeFetcher{articles: articles},
		Summarizer: sum,
		OGP:        ogpFetcher,
		Bluesky:    bsky,
		Provider:   "claude",
		Model:      "claude-sonnet-5-5",
		Out:        &buf,
		Now:        func() time.Time { return time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC) },
	}

	res, err := runner.Run(context.Background(), testConfig(true), Options{})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if bsky.loginCalls != 0 || len(bsky.posts) != 0 {
		t.Errorf("dry-run must not call Bluesky API (login=%d, posts=%d)", bsky.loginCalls, len(bsky.posts))
	}
	if sum.gotMin != 5 || sum.gotMax != 8 {
		t.Errorf("expected min=5, max=8 passed to summarizer, got %d..%d", sum.gotMin, sum.gotMax)
	}
	if len(res.Prepared) != 2 {
		t.Fatalf("expected 2 prepared posts, got %d", len(res.Prepared))
	}
	if res.Prepared[0].Card.Title != "OG Title 1" {
		t.Errorf("expected OGP title override, got %q", res.Prepared[0].Card.Title)
	}
	if res.Prepared[1].Card.Title != "Headline 2" {
		t.Errorf("expected RSS fallback title on OGP error, got %q", res.Prepared[1].Card.Title)
	}
	if !strings.Contains(buf.String(), "DRY RUN (2 posts") {
		t.Errorf("unexpected dry-run output:\n%s", buf.String())
	}
}

func TestRunnerLivePostsIndividuallyWithExternalCards(t *testing.T) {
	articles := []rss.Article{
		{Source: "RTÉ", Title: "News 1", Description: "Desc 1", Link: "https://example.ie/1"},
		{Source: "RTÉ", Title: "News 2", Description: "Desc 2", Link: "https://example.ie/2"},
	}
	sum := &fakeSummarizer{
		posts: []llm.NewsPost{
			{Article: articles[0], Text: "要約1"},
			{Article: articles[1], Text: "要約2"},
		},
	}
	ogpFetcher := &fakeOGP{
		metaByURL: map[string]ogp.Metadata{
			"https://example.ie/1": {Title: "OG 1", Description: "OG Desc 1", ImageURL: "https://example.ie/1.jpg"},
			"https://example.ie/2": {Title: "OG 2", Description: "OG Desc 2", ImageURL: "https://example.ie/2.jpg"},
		},
		imgByURL: map[string]ogp.Image{
			"https://example.ie/1.jpg": {Data: []byte("jpg"), MimeType: "image/jpeg"},
		},
		imgErrURL: map[string]error{
			"https://example.ie/2.jpg": errors.New("403 forbidden"),
		},
	}
	bsky := &fakeBluesky{}

	runner := &Runner{
		Fetcher:    &fakeFetcher{articles: articles},
		Summarizer: sum,
		OGP:        ogpFetcher,
		Bluesky:    bsky,
		Provider:   "claude",
		Model:      "claude-sonnet-5-5",
		Out:        &bytes.Buffer{},
	}

	res, err := runner.Run(context.Background(), testConfig(false), Options{})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if bsky.loginCalls != 1 {
		t.Errorf("expected 1 login call, got %d", bsky.loginCalls)
	}
	if len(res.Posted) != 2 || len(bsky.posts) != 2 {
		t.Fatalf("expected 2 individual posts, got %d", len(bsky.posts))
	}
	if bsky.uploadCalls != 1 {
		t.Errorf("expected 1 successful thumbnail upload, got %d", bsky.uploadCalls)
	}
	if bsky.posts[0].card.Thumb == nil {
		t.Errorf("expected first post to include uploaded thumbnail")
	}
	if bsky.posts[1].card.Thumb != nil {
		t.Errorf("expected second post to omit thumbnail after fetch error")
	}
}

func TestRunnerRSSOnlyMode(t *testing.T) {
	var buf bytes.Buffer
	runner := &Runner{
		Fetcher: &fakeFetcher{
			articles: []rss.Article{
				{Source: "RTÉ", Title: "Breaking News", PublishedAt: time.Date(2026, 11, 30, 7, 30, 0, 0, time.UTC)},
			},
		},
		Out: &buf,
	}

	res, err := runner.Run(context.Background(), testConfig(true), Options{RSSOnly: true})
	if err != nil {
		t.Fatalf("RSSOnly run failed: %v", err)
	}
	if res.CollectedCount != 1 {
		t.Errorf("CollectedCount = %d, want 1", res.CollectedCount)
	}
	if !strings.Contains(buf.String(), "Breaking News") {
		t.Errorf("expected headline in output, got %q", buf.String())
	}
}

func TestRunnerSkipsWhenNoRecentArticles(t *testing.T) {
	bsky := &fakeBluesky{}
	runner := &Runner{
		Fetcher: &fakeFetcher{articles: nil},
		Bluesky: bsky,
		Out:     &bytes.Buffer{},
	}

	res, err := runner.Run(context.Background(), testConfig(false), Options{})
	if err != nil {
		t.Fatalf("expected clean skip when 0 recent articles, got: %v", err)
	}
	if res.CollectedCount != 0 || len(res.Posted) != 0 || bsky.loginCalls != 0 {
		t.Errorf("expected no posts or login when 0 articles, got res=%+v login=%d", res, bsky.loginCalls)
	}
}

func TestRunnerFirestorePostsVerifiedAndUnverifiedItems(t *testing.T) {
	reader := &fakeEditionReader{
		edition: &firestore.Edition{
			EditionID: "2026-12-20-am",
			Status:    "ready",
			Model:     "gemini-helium",
			Items: []firestore.Item{
				{
					ID:          "1",
					Priority:    1,
					Source:      "Met Éireann",
					URL:         "https://met.ie/warnings",
					URLVerified: true,
					Headline:    "8県に強風警報",
					Lead:        "西部に黄色の強風警報が発令されました。",
					Detail:      "飛来物や交通の乱れに注意してください。",
				},
				{
					ID:          "2",
					Priority:    3,
					Source:      "RTÉ",
					URL:         "https://unverified.example/news",
					URLVerified: false,
					Headline:    "イベント情報",
					Lead:        "ダブリンで冬のイベントが開催されます。",
					Detail:      "入場無料です。",
				},
			},
		},
	}
	ogpFetcher := &fakeOGP{
		metaByURL: map[string]ogp.Metadata{
			"https://met.ie/warnings": {Title: "Met Éireann Warnings", Description: "Wind warning"},
		},
	}
	bsky := &fakeBluesky{}
	runner := &Runner{
		Editions: reader,
		OGP:      ogpFetcher,
		Bluesky:  bsky,
		Provider: "firestore",
		Model:    "ireland-news",
		Out:      &bytes.Buffer{},
		Now:      func() time.Time { return time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC) },
	}
	cfg := testConfig(false)
	cfg.DataSource = "firestore"
	cfg.GCPProjectID = "renbaitter"
	cfg.FirestoreDatabaseID = "ireland-news"

	res, err := runner.Run(context.Background(), cfg, Options{})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if reader.gotID != "2026-12-20-am" {
		t.Errorf("got editionID = %q, want 2026-12-20-am", reader.gotID)
	}
	if len(res.Posted) != 2 || len(bsky.posts) != 2 {
		t.Fatalf("expected 2 posts, got %d", len(bsky.posts))
	}
	if bsky.posts[0].card == nil || bsky.posts[0].card.URI != "https://met.ie/warnings" {
		t.Errorf("expected external card for verified URL, got %+v", bsky.posts[0].card)
	}
	if bsky.posts[1].card != nil {
		t.Errorf("expected no external card for unverified URL, got %+v", bsky.posts[1].card)
	}
	if !strings.Contains(bsky.posts[0].text, "【8県に強風警報】") || !strings.Contains(bsky.posts[0].text, "#アイルランドニュース") {
		t.Errorf("unexpected post text:\n%s", bsky.posts[0].text)
	}
}

func TestRunnerFirestoreSkipsWhenNotFound(t *testing.T) {
	bsky := &fakeBluesky{}
	runner := &Runner{
		Editions: &fakeEditionReader{err: firestore.ErrNotFound},
		Bluesky:  bsky,
		Out:      &bytes.Buffer{},
	}
	cfg := testConfig(false)
	cfg.DataSource = "firestore"
	cfg.GCPProjectID = "renbaitter"

	res, err := runner.Run(context.Background(), cfg, Options{})
	if err != nil {
		t.Fatalf("expected clean skip on ErrNotFound, got: %v", err)
	}
	if len(res.Posted) != 0 || bsky.loginCalls != 0 {
		t.Errorf("expected no login or posts, got login=%d posts=%d", bsky.loginCalls, len(res.Posted))
	}
}
