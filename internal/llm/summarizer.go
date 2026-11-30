// Package llm provides LLM clients and article selection/summarization for Bluesky posts.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rivo/uniseg"

	"news_bot/internal/rss"
	"news_bot/prompts"
)

const (
	// MaxBlueskyGraphemes is Bluesky's per-post grapheme limit.
	MaxBlueskyGraphemes = 300
	// MaxBlueskyBytes is Bluesky's per-post UTF-8 byte limit.
	MaxBlueskyBytes = 3000
	defaultMaxRetry = 2
	maxPromptItems  = 50
)

// TextGenerator is implemented by LLM backends (Claude, Gemini, etc.).
type TextGenerator interface {
	GenerateText(ctx context.Context, systemPrompt, userPrompt string) (string, error)
	ProviderName() string
	ModelName() string
}

// NewsPost pairs a selected RSS article with its Bluesky-ready Japanese post text.
type NewsPost struct {
	Article rss.Article
	Text    string
}

// Summarizer selects and summarizes RSS articles into individual Japanese Bluesky posts.
type Summarizer struct {
	Generator TextGenerator
}

// NewSummarizer creates a Summarizer backed by the given TextGenerator.
func NewSummarizer(gen TextGenerator) *Summarizer {
	return &Summarizer{Generator: gen}
}

type summaryItem struct {
	ArticleIndex int    `json:"article_index"`
	Summary      string `json:"summary"`
}

// SummarizeArticles selects between minItems and maxItems articles from the RSS list
// and builds one Bluesky-ready post per article (guaranteed <= 300 graphemes and <= 3000 bytes).
func (s *Summarizer) SummarizeArticles(
	ctx context.Context,
	articles []rss.Article,
	localDate time.Time,
	hashtags string,
	minItems, maxItems int,
) ([]NewsPost, error) {
	if len(articles) == 0 {
		return nil, errors.New("no articles provided")
	}

	if minItems <= 0 {
		minItems = 5
	}
	if maxItems <= 0 {
		maxItems = 8
	}
	if maxItems < minItems {
		maxItems = minItems
	}

	candidates := articles
	if len(candidates) > maxPromptItems {
		candidates = candidates[:maxPromptItems]
	}

	effMax := min(maxItems, len(candidates))
	effMin := min(minItems, effMax)

	footer := strings.TrimSpace(hashtags)
	overhead := 0
	if footer != "" {
		overhead = 2 + GraphemeCount(footer) // "\n\n" + footer
	}
	maxSummaryGraphemes := MaxBlueskyGraphemes - overhead
	if maxSummaryGraphemes < 60 {
		return nil, fmt.Errorf("hashtags leave too little space (%d graphemes)", maxSummaryGraphemes)
	}

	targetSummary := min(180, maxSummaryGraphemes-20)
	if targetSummary < 60 {
		targetSummary = maxSummaryGraphemes
	}

	articleBlock := formatArticlesForPrompt(candidates)
	systemPrompt := strings.TrimSpace(prompts.SystemPrompt)
	baseUserPrompt := strings.NewReplacer(
		"{{DATE}}", fmt.Sprintf("%d/%d", localDate.Month(), localDate.Day()),
		"{{MIN_ITEMS}}", fmt.Sprintf("%d", effMin),
		"{{MAX_ITEMS}}", fmt.Sprintf("%d", effMax),
		"{{TARGET_CHARS}}", fmt.Sprintf("%d", targetSummary),
		"{{MAX_CHARS}}", fmt.Sprintf("%d", maxSummaryGraphemes),
		"{{ARTICLES}}", articleBlock,
	).Replace(strings.TrimSpace(prompts.UserPromptTemplate))

	var bestPosts []NewsPost
	var lastErr error
	prompt := baseUserPrompt

	for attempt := 0; attempt <= defaultMaxRetry; attempt++ {
		raw, err := s.Generator.GenerateText(ctx, systemPrompt, prompt)
		if err != nil {
			return nil, fmt.Errorf("generate summaries with %s: %w", s.Generator.ProviderName(), err)
		}

		items, err := parseSummaryItems(raw)
		if err != nil {
			lastErr = err
			prompt = fmt.Sprintf(
				"前回の出力は有効な JSON 配列として解析できませんでした（エラー: %v）。必ず前置きやコードブロックなしの JSON 配列 [{\"article_index\": 1, \"summary\": \"...\"}] のみで %d〜%d 件出力してください。\n\n%s",
				err, effMin, effMax, baseUserPrompt,
			)
			continue
		}

		posts := buildNewsPosts(items, candidates, footer, maxSummaryGraphemes, effMax)
		if len(posts) > len(bestPosts) {
			bestPosts = posts
		}
		if len(posts) >= effMin {
			return posts, nil
		}

		lastErr = fmt.Errorf("selected %d articles (wanted %d-%d)", len(posts), effMin, effMax)
		prompt = fmt.Sprintf(
			"前回の出力では有効な記事が %d 件しか選ばれませんでした。必ず %d〜%d 件の異なる記事を選び、有効な article_index (1〜%d) と各 %d 文字以内の日本語要約を JSON 配列のみで出力してください。\n\n%s",
			len(posts), effMin, effMax, len(candidates), maxSummaryGraphemes, baseUserPrompt,
		)
	}

	if len(bestPosts) > 0 {
		return bestPosts, nil
	}
	return nil, fmt.Errorf("%s failed to produce valid article summaries: %w", s.Generator.ProviderName(), lastErr)
}

func formatArticlesForPrompt(articles []rss.Article) string {
	var sb strings.Builder
	for i, a := range articles {
		fmt.Fprintf(&sb, "%d. [%s] %s\n", i+1, a.Source, a.Title)
		if a.Description != "" {
			fmt.Fprintf(&sb, "   %s\n", a.Description)
		}
	}
	return sb.String()
}

func parseSummaryItems(raw string) ([]summaryItem, error) {
	cleaned := stripCodeFences(raw)
	if cleaned == "" {
		return nil, errors.New("empty response")
	}

	jsonPayload := extractJSONArray(cleaned)
	var items []summaryItem
	if err := json.Unmarshal([]byte(jsonPayload), &items); err != nil {
		return nil, fmt.Errorf("unmarshal summary JSON: %w", err)
	}
	if len(items) == 0 {
		return nil, errors.New("empty summary array")
	}
	return items, nil
}

func stripCodeFences(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl != -1 {
			s = s[nl+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}

func extractJSONArray(s string) string {
	start := strings.IndexByte(s, '[')
	end := strings.LastIndexByte(s, ']')
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

func buildNewsPosts(items []summaryItem, candidates []rss.Article, footer string, maxSummaryGraphemes, maxCount int) []NewsPost {
	seen := make(map[int]struct{}, len(items))
	posts := make([]NewsPost, 0, min(len(items), maxCount))

	for _, item := range items {
		if len(posts) >= maxCount {
			break
		}
		if item.ArticleIndex < 1 || item.ArticleIndex > len(candidates) {
			continue
		}
		if _, dup := seen[item.ArticleIndex]; dup {
			continue
		}

		summary := sanitizeSummary(item.Summary)
		if summary == "" {
			continue
		}

		seen[item.ArticleIndex] = struct{}{}
		text := assembleArticlePost(summary, footer, maxSummaryGraphemes)
		posts = append(posts, NewsPost{
			Article: candidates[item.ArticleIndex-1],
			Text:    text,
		})
	}
	return posts
}

func sanitizeSummary(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "**", "")
	lines := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		for _, prefix := range []string{"- ", "* ", "• ", "・ "} {
			if strings.HasPrefix(l, prefix) {
				l = strings.TrimSpace(strings.TrimPrefix(l, prefix))
				break
			}
		}
		l = strings.TrimPrefix(l, "・")
		l = strings.TrimSpace(l)
		if l != "" {
			cleaned = append(cleaned, l)
		}
	}
	return strings.Join(cleaned, "\n")
}

func assembleArticlePost(summary, footer string, maxSummaryGraphemes int) string {
	body := truncateGraphemes(summary, maxSummaryGraphemes)
	post := joinSummaryAndFooter(body, footer)

	// Guard against both Bluesky's 300-grapheme limit and 3000-byte UTF-8 limit.
	for len(post) > MaxBlueskyBytes || GraphemeCount(post) > MaxBlueskyGraphemes {
		cur := GraphemeCount(body)
		if cur <= 1 {
			break
		}
		body = truncateGraphemes(body, cur-1)
		post = joinSummaryAndFooter(body, footer)
	}
	return post
}

func joinSummaryAndFooter(body, footer string) string {
	if footer == "" {
		return body
	}
	return body + "\n\n" + footer
}

// GraphemeCount returns the number of Unicode grapheme clusters (matching Bluesky's limit).
func GraphemeCount(s string) int {
	return uniseg.GraphemeClusterCount(s)
}

func truncateGraphemes(s string, maxLen int) string {
	if GraphemeCount(s) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return "…"
	}
	var sb strings.Builder
	g := uniseg.NewGraphemes(s)
	count := 0
	for g.Next() {
		if count >= maxLen-1 {
			break
		}
		sb.WriteString(g.Str())
		count++
	}
	sb.WriteString("…")
	return strings.TrimSpace(sb.String())
}
