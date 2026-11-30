// Package bot orchestrates RSS fetching, LLM summarization, OGP card enrichment, and Bluesky posting.
package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"news_bot/internal/bluesky"
	"news_bot/internal/config"
	"news_bot/internal/llm"
	"news_bot/internal/ogp"
	"news_bot/internal/rss"
)

// ArticleFetcher fetches and deduplicates RSS articles.
type ArticleFetcher interface {
	FetchAll(ctx context.Context, feedURLs []string, now time.Time) ([]rss.Article, error)
}

// ArticleSummarizer selects and summarizes RSS articles into individual posts.
type ArticleSummarizer interface {
	SummarizeArticles(ctx context.Context, articles []rss.Article, localDate time.Time, hashtags string, minItems, maxItems int) ([]llm.NewsPost, error)
}

// OGPFetcher retrieves Open Graph metadata and thumbnail images for link cards.
type OGPFetcher interface {
	FetchMetadata(ctx context.Context, rawURL string) (ogp.Metadata, error)
	FetchImage(ctx context.Context, imageURL string, maxBytes int) (ogp.Image, error)
}

// BlueskyClient authenticates and publishes posts with external link cards to Bluesky.
type BlueskyClient interface {
	Login(ctx context.Context, handle, appPassword string) (*bluesky.Session, error)
	UploadBlob(ctx context.Context, sess *bluesky.Session, data []byte, mimeType string) (*bluesky.BlobRef, error)
	PostWithExternal(ctx context.Context, sess *bluesky.Session, text string, langs []string, external *bluesky.ExternalCard) (*bluesky.CreateRecordResponse, error)
}

// Options controls execution mode flags for a single bot run.
type Options struct {
	RSSOnly bool
}

// PreparedPost holds a post ready for dry-run inspection or Bluesky publication.
type PreparedPost struct {
	Post     llm.NewsPost
	Card     *bluesky.ExternalCard
	ImageURL string
}

// RunResult summarizes the outcome of a bot execution.
type RunResult struct {
	CollectedCount int
	Prepared       []PreparedPost
	Posted         []bluesky.CreateRecordResponse
}

// Runner coordinates all stages of the news bot pipeline.
type Runner struct {
	Fetcher    ArticleFetcher
	Summarizer ArticleSummarizer
	OGP        OGPFetcher
	Bluesky    BlueskyClient
	Provider   string
	Model      string
	Out        io.Writer
	Now        func() time.Time
}

// Run executes the news bot pipeline according to cfg and opts.
func (r *Runner) Run(ctx context.Context, cfg *config.Config, opts Options) (*RunResult, error) {
	nowFunc := r.Now
	if nowFunc == nil {
		nowFunc = time.Now
	}
	out := r.Out
	if out == nil {
		out = os.Stdout
	}

	nowLocal := nowFunc().In(cfg.Location)
	slog.Info("starting Ireland news bot",
		"local_time", nowLocal.Format(time.RFC3339),
		"timezone", cfg.Timezone,
		"feeds", len(cfg.RSSFeeds),
		"provider", cfg.LLMProvider,
		"min_items", cfg.MinNewsItems,
		"max_items", cfg.MaxNewsItems,
		"dry_run", cfg.DryRun,
	)

	articles, err := r.Fetcher.FetchAll(ctx, cfg.RSSFeeds, nowLocal)
	if err != nil {
		return nil, fmt.Errorf("fetch RSS: %w", err)
	}
	slog.Info("collected articles", "count", len(articles))

	res := &RunResult{CollectedCount: len(articles)}

	if len(articles) == 0 {
		slog.Info("no articles within lookback window; skipping posting", "lookback_hours", cfg.LookbackHours)
		return res, nil
	}

	if opts.RSSOnly {
		for i, a := range articles {
			if i >= 15 {
				break
			}
			fmt.Fprintf(out, "%2d. [%s] %s (%s)\n", i+1, a.Source, a.Title, a.PublishedAt.In(cfg.Location).Format("01/02 15:04"))
		}
		return res, nil
	}

	posts, err := r.Summarizer.SummarizeArticles(ctx, articles, nowLocal, cfg.Hashtags, cfg.MinNewsItems, cfg.MaxNewsItems)
	if err != nil {
		return nil, fmt.Errorf("summarize articles: %w", err)
	}
	slog.Info("generated individual news posts", "count", len(posts), "provider", r.Provider, "model", r.Model)

	prepared := make([]PreparedPost, 0, len(posts))
	for _, p := range posts {
		prepared = append(prepared, r.preparePost(ctx, p))
	}
	res.Prepared = prepared

	if cfg.DryRun {
		r.printDryRun(out, prepared)
		return res, nil
	}

	sess, err := r.Bluesky.Login(ctx, cfg.BlueskyHandle, cfg.BlueskyAppPassword)
	if err != nil {
		return res, fmt.Errorf("bluesky login: %w", err)
	}

	var postErrs []error
	for i, item := range prepared {
		card := cloneCard(item.Card)
		if card != nil && item.ImageURL != "" && r.OGP != nil {
			thumb, err := r.uploadThumbnail(ctx, sess, item.ImageURL)
			if err != nil {
				slog.Warn("skipping link card thumbnail", "index", i+1, "url", item.ImageURL, "error", err)
			} else {
				card.Thumb = thumb
			}
		}

		created, err := r.Bluesky.PostWithExternal(ctx, sess, item.Post.Text, []string{"ja"}, card)
		if err != nil {
			slog.Error("failed to post article to Bluesky", "index", i+1, "title", item.Post.Article.Title, "error", err)
			postErrs = append(postErrs, fmt.Errorf("post %d (%s): %w", i+1, item.Post.Article.Title, err))
			continue
		}

		res.Posted = append(res.Posted, *created)
		slog.Info("posted article to Bluesky",
			"index", i+1,
			"total", len(prepared),
			"uri", created.URI,
			"cid", created.CID,
			"link", item.Post.Article.Link,
		)
	}

	if len(postErrs) > 0 {
		return res, fmt.Errorf("failed to publish %d of %d posts: %w", len(postErrs), len(prepared), errors.Join(postErrs...))
	}
	return res, nil
}

func (r *Runner) preparePost(ctx context.Context, post llm.NewsPost) PreparedPost {
	link := strings.TrimSpace(post.Article.Link)
	if link == "" {
		return PreparedPost{Post: post}
	}

	card := &bluesky.ExternalCard{
		URI:         link,
		Title:       strings.TrimSpace(post.Article.Title),
		Description: strings.TrimSpace(post.Article.Description),
	}

	var imageURL string
	if r.OGP != nil {
		meta, err := r.OGP.FetchMetadata(ctx, link)
		if err != nil {
			slog.Warn("OGP metadata fetch failed; using RSS fallback", "url", link, "error", err)
		} else {
			if meta.Title != "" {
				card.Title = meta.Title
			}
			if meta.Description != "" {
				card.Description = meta.Description
			}
			imageURL = meta.ImageURL
		}
	}

	return PreparedPost{
		Post:     post,
		Card:     card,
		ImageURL: imageURL,
	}
}

func (r *Runner) uploadThumbnail(ctx context.Context, sess *bluesky.Session, imageURL string) (*bluesky.BlobRef, error) {
	img, err := r.OGP.FetchImage(ctx, imageURL, bluesky.MaxThumbBytes)
	if err != nil {
		return nil, err
	}
	return r.Bluesky.UploadBlob(ctx, sess, img.Data, img.MimeType)
}

func (r *Runner) printDryRun(out io.Writer, prepared []PreparedPost) {
	fmt.Fprintf(out, "========== DRY RUN (%d posts, %s/%s) ==========\n", len(prepared), r.Provider, r.Model)
	for i, item := range prepared {
		graphemes := llm.GraphemeCount(item.Post.Text)
		fmt.Fprintf(out, "\n--- Post %d/%d (%d / %d graphemes) [%s] ---\n",
			i+1, len(prepared), graphemes, bluesky.MaxPostGraphemes, item.Post.Article.Source)
		fmt.Fprintln(out, item.Post.Text)
		if item.Card != nil {
			fmt.Fprintf(out, "[External Card]\n  URL:   %s\n  Title: %s\n", item.Card.URI, item.Card.Title)
			if item.Card.Description != "" {
				fmt.Fprintf(out, "  Desc:  %s\n", item.Card.Description)
			}
			if item.ImageURL != "" {
				fmt.Fprintf(out, "  Image: %s\n", item.ImageURL)
			}
		}
	}
	fmt.Fprintln(out, "\n==================================================")
}

func cloneCard(c *bluesky.ExternalCard) *bluesky.ExternalCard {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}
