package config

import (
	"os"
	"path/filepath"
	"testing"
)

func clearConfigEnv(t *testing.T) {
	t.Helper()
	keys := []string{
		"DATA_SOURCE",
		"GCP_PROJECT_ID",
		"GOOGLE_CLOUD_PROJECT",
		"FIRESTORE_DATABASE_ID",
		"EDITION_ID",
		"LLM_PROVIDER",
		"ANTHROPIC_API_KEY",
		"CLAUDE_API_KEY",
		"CLAUDE_MODEL",
		"GEMINI_API_KEY",
		"GEMINI_MODEL",
		"BLUESKY_HANDLE",
		"BLUESKY_APP_PASSWORD",
		"BLUESKY_PDS_HOST",
		"RSS_FEEDS",
		"MAX_ITEMS_PER_FEED",
		"LOOKBACK_HOURS",
		"MIN_NEWS_ITEMS",
		"MAX_NEWS_ITEMS",
		"TIMEZONE",
		"POST_HASHTAGS",
		"DRY_RUN",
	}
	for _, k := range keys {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

func TestLoadDefaultsWithFirestoreDryRun(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("GCP_PROJECT_ID", "renbaitter")

	cfg, err := Load(true, false)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.DataSource != "firestore" {
		t.Errorf("DataSource = %q, want firestore", cfg.DataSource)
	}
	if cfg.GCPProjectID != "renbaitter" || cfg.FirestoreDatabaseID != DefaultFirestoreDatabaseID {
		t.Errorf("firestore config = %q/%q", cfg.GCPProjectID, cfg.FirestoreDatabaseID)
	}
	if !cfg.DryRun {
		t.Errorf("expected DryRun=true")
	}
}

func TestLoadDefaultsWithClaudeDryRun(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DATA_SOURCE", "rss")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test")

	cfg, err := Load(true, false)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.LLMProvider != "claude" {
		t.Errorf("provider = %q, want claude", cfg.LLMProvider)
	}
	if cfg.MinNewsItems != DefaultMinNewsItems || cfg.MaxNewsItems != DefaultMaxNewsItems {
		t.Errorf("news item range = %d..%d, want %d..%d",
			cfg.MinNewsItems, cfg.MaxNewsItems, DefaultMinNewsItems, DefaultMaxNewsItems)
	}
	if cfg.LookbackHours != 12 {
		t.Errorf("LookbackHours = %d, want 12", cfg.LookbackHours)
	}
	if !cfg.DryRun {
		t.Errorf("expected DryRun=true")
	}
	if len(cfg.RSSFeeds) != len(DefaultRSSFeeds) {
		t.Errorf("feeds count = %d, want %d", len(cfg.RSSFeeds), len(DefaultRSSFeeds))
	}
}

func TestLoadInvalidNewsItemRange(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("MIN_NEWS_ITEMS", "9")
	t.Setenv("MAX_NEWS_ITEMS", "8")

	if _, err := Load(true, true); err == nil {
		t.Fatal("expected error when MIN_NEWS_ITEMS > MAX_NEWS_ITEMS")
	}
}

func TestLoadRequiresBlueskyCredentialsWhenLive(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("GCP_PROJECT_ID", "renbaitter")

	if _, err := Load(false, false); err == nil {
		t.Fatal("expected error when Bluesky credentials are missing in live mode")
	}

	t.Setenv("BLUESKY_HANDLE", "@irelandnews.bsky.social")
	t.Setenv("BLUESKY_APP_PASSWORD", "abcd-efgh-ijkl-mnop")

	cfg, err := Load(false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.BlueskyHandle != "irelandnews.bsky.social" {
		t.Errorf("expected @ prefix stripped, got %q", cfg.BlueskyHandle)
	}
}

func TestLoadDotEnvDoesNotOverwriteExisting(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	content := "# comment\nLLM_PROVIDER=gemini\nexport POST_HASHTAGS=\"#test\"\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp .env: %v", err)
	}

	t.Setenv("LLM_PROVIDER", "claude")
	t.Setenv("POST_HASHTAGS", "")
	_ = os.Unsetenv("POST_HASHTAGS")

	if err := LoadDotEnv(envPath); err != nil {
		t.Fatalf("LoadDotEnv failed: %v", err)
	}
	if got := os.Getenv("LLM_PROVIDER"); got != "claude" {
		t.Errorf("LLM_PROVIDER overwritten: got %q, want claude", got)
	}
	if got := os.Getenv("POST_HASHTAGS"); got != "#test" {
		t.Errorf("POST_HASHTAGS = %q, want #test", got)
	}
}
