package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"time"
	_ "time/tzdata"

	"news_bot/internal/bluesky"
	"news_bot/internal/bot"
	"news_bot/internal/config"
	"news_bot/internal/llm"
	"news_bot/internal/ogp"
	"news_bot/internal/rss"
)

func main() {
	dryRun := flag.Bool("dry-run", false, "Fetch RSS and generate summaries without posting to Bluesky")
	rssOnly := flag.Bool("rss-only", false, "Fetch and print RSS headlines only (no LLM or Bluesky API calls)")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	if err := config.LoadDotEnv(".env"); err != nil {
		slog.Warn("failed to load .env", "error", err)
	}

	cfg, err := config.Load(*dryRun, *rssOnly)
	if err != nil {
		slog.Error("configuration error", "error", err)
		os.Exit(1)
	}

	runner := newRunner(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	if _, err := runner.Run(ctx, cfg, bot.Options{RSSOnly: *rssOnly}); err != nil {
		slog.Error("job failed", "error", err)
		os.Exit(1)
	}
}

func newRunner(cfg *config.Config) *bot.Runner {
	var gen llm.TextGenerator
	switch cfg.LLMProvider {
	case "claude":
		gen = llm.NewClaudeClient(cfg.AnthropicAPIKey, cfg.ClaudeModel)
	default:
		gen = llm.NewGeminiClient(cfg.GeminiAPIKey, cfg.GeminiModel)
	}

	return &bot.Runner{
		Fetcher:    rss.NewFetcher(cfg.MaxItemsPerFeed, time.Duration(cfg.LookbackHours)*time.Hour),
		Summarizer: llm.NewSummarizer(gen),
		OGP:        ogp.NewFetcher(),
		Bluesky:    bluesky.NewClient(cfg.BlueskyPDSHost),
		Provider:   gen.ProviderName(),
		Model:      gen.ModelName(),
		Out:        os.Stdout,
	}
}
