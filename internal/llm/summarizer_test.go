package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"news_bot/internal/rss"
)

func sampleArticles(n int) []rss.Article {
	out := make([]rss.Article, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, rss.Article{
			Source:      "RTÉ Ireland",
			Title:       fmt.Sprintf("Ireland News Headline %d", i),
			Description: fmt.Sprintf("Details for headline %d affecting daily life in Dublin.", i),
			Link:        fmt.Sprintf("https://www.rte.ie/news/%d", i),
		})
	}
	return out
}

func TestClaudeSummarizeArticlesAndRetryOnTooFew(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("x-api-key") != "sk-ant-test" {
			t.Errorf("missing x-api-key header")
		}
		if r.Header.Get("anthropic-version") != AnthropicAPIVersion {
			t.Errorf("missing anthropic-version header")
		}

		n := calls.Add(1)
		var text string
		if n == 1 {
			// First attempt returns fewer than 5 items -> should trigger retry.
			text = `[{"article_index": 1, "summary": "ダブリンで交通機関のダイヤ改定が発表されました。"}]`
		} else {
			text = "```json\n" + `[
				{"article_index": 1, "summary": "ダブリンで公共交通の運賃改定が発表されました。"},
				{"article_index": 2, "summary": "西部地域に大雨の黄警報が発令されています。"},
				{"article_index": 2, "summary": "重複インデックスは無視されるべきです。"},
				{"article_index": 3, "summary": "公共サービス労組がストライキ日程を協議しています。"},
				{"article_index": 4, "summary": "アイルランド政府が新たな住宅支援策を公表しました。"},
				{"article_index": 5, "summary": "` + strings.Repeat("非常に長い記事の要約テキストです。", 30) + `"},
				{"article_index": 99, "summary": "範囲外のインデックスは無視されます。"}
			]` + "\n```"
		}

		resp := map[string]any{
			"content": []any{
				map[string]any{"type": "thinking", "thinking": "internal"},
				map[string]any{"type": "text", "text": text},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	c := NewClaudeClient("sk-ant-test", "claude-sonnet-5-5")
	c.BaseURL = srv.URL
	s := NewSummarizer(c)

	posts, err := s.SummarizeArticles(
		context.Background(),
		sampleArticles(8),
		time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC),
		"#アイルランドニュース #アイルランド",
		5,
		8,
	)
	if err != nil {
		t.Fatalf("SummarizeArticles failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("expected 2 API calls (1 retry), got %d", calls.Load())
	}
	if len(posts) != 5 {
		t.Fatalf("expected 5 valid deduplicated posts, got %d", len(posts))
	}
	for i, p := range posts {
		if GraphemeCount(p.Text) > MaxBlueskyGraphemes {
			t.Errorf("post %d exceeds %d graphemes: %d", i, MaxBlueskyGraphemes, GraphemeCount(p.Text))
		}
		if len(p.Text) > MaxBlueskyBytes {
			t.Errorf("post %d exceeds %d bytes: %d", i, MaxBlueskyBytes, len(p.Text))
		}
		if !strings.Contains(p.Text, "#アイルランドニュース") {
			t.Errorf("post %d missing hashtags: %q", i, p.Text)
		}
		if p.Article.Link == "" {
			t.Errorf("post %d missing linked article", i)
		}
	}
}

func TestGeminiSummarizeArticlesCapsAtMaxItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "test-key" {
			t.Errorf("missing api key header")
		}
		items := make([]summaryItem, 0, 10)
		for i := 1; i <= 10; i++ {
			items = append(items, summaryItem{
				ArticleIndex: i,
				Summary:      fmt.Sprintf("アイルランドの最新ニュース要約 %d 件目です。", i),
			})
		}
		rawJSON, _ := json.Marshal(items)
		resp := map[string]any{
			"candidates": []any{
				map[string]any{
					"content": map[string]any{
						"parts": []any{
							map[string]any{"text": "internal thought", "thought": true},
							map[string]any{"text": string(rawJSON)},
						},
					},
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	c := NewGeminiClient("test-key", "gemini-4-hydrogen")
	c.BaseURL = srv.URL
	s := NewSummarizer(c)

	posts, err := s.SummarizeArticles(
		context.Background(),
		sampleArticles(10),
		time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC),
		"#アイルランドニュース",
		5,
		8,
	)
	if err != nil {
		t.Fatalf("SummarizeArticles failed: %v", err)
	}
	if len(posts) != 8 {
		t.Fatalf("expected posts capped at maxItems=8, got %d", len(posts))
	}
	for _, p := range posts {
		if strings.Contains(p.Text, "internal thought") {
			t.Errorf("thought part leaked into output: %s", p.Text)
		}
	}
}

func TestSummarizeArticlesRetriesInvalidJSON(t *testing.T) {
	var calls atomic.Int32
	gen := &stubGenerator{
		fn: func() (string, error) {
			if calls.Add(1) == 1 {
				return "not valid json at all", nil
			}
			return `[{"article_index": 1, "summary": "有効な要約です。"}]`, nil
		},
	}

	s := NewSummarizer(gen)
	posts, err := s.SummarizeArticles(context.Background(), sampleArticles(1), time.Now(), "", 5, 8)
	if err != nil {
		t.Fatalf("SummarizeArticles failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("expected 2 calls, got %d", calls.Load())
	}
	if len(posts) != 1 || posts[0].Text != "有効な要約です。" {
		t.Errorf("unexpected posts: %+v", posts)
	}
}

type stubGenerator struct {
	fn func() (string, error)
}

func (s *stubGenerator) GenerateText(_ context.Context, _, _ string) (string, error) { return s.fn() }
func (s *stubGenerator) ProviderName() string                                        { return "stub" }
func (s *stubGenerator) ModelName() string                                           { return "stub-v1" }
