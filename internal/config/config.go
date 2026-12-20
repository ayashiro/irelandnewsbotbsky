package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultDataSource          = "firestore"
	DefaultFirestoreDatabaseID = "ireland-news"
	DefaultClaudeModel         = "claude-sonnet-5-5"
	DefaultGeminiModel         = "gemini-4-hydrogen"
	DefaultBlueskyPDSHost      = "https://bsky.social"
	DefaultTimezone            = "Europe/Dublin"
	DefaultHashtags            = "#アイルランドニュース #アイルランド"
	DefaultMaxItemsPerRSS      = 15
	DefaultLookbackHours       = 12
	DefaultMinNewsItems        = 5
	DefaultMaxNewsItems        = 8
)

var DefaultRSSFeeds = []string{
	"https://www.met.ie/warningsxml/rss.xml",
	"https://www.rte.ie/feeds/rss/?index=/news/ireland/",
	"https://www.rte.ie/feeds/rss/?index=/news/dublin/",
	"https://www.breakingnews.ie/feed/ireland.rss",
	"https://www.thejournal.ie/feed/",
	"https://www.dublinlive.ie/news/?service=rss",
}

// Config holds all runtime settings loaded from environment variables.
type Config struct {
	DataSource          string // "firestore" or "rss"
	GCPProjectID        string
	FirestoreDatabaseID string
	EditionID           string
	LLMProvider         string // "claude" or "gemini" (used when DataSource == "rss")
	AnthropicAPIKey     string
	ClaudeModel         string
	GeminiAPIKey        string
	GeminiModel         string
	BlueskyHandle       string
	BlueskyAppPassword  string
	BlueskyPDSHost      string
	RSSFeeds            []string
	MaxItemsPerFeed     int
	LookbackHours       int
	MinNewsItems        int
	MaxNewsItems        int
	Timezone            string
	Location            *time.Location
	Hashtags            string
	DryRun              bool
}

// LoadDotEnv loads KEY=VALUE pairs from a local .env file if present.
// Existing environment variables are never overwritten.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 {
			if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
				v = v[1 : len(v)-1]
			}
		}
		if k == "" {
			continue
		}
		if _, exists := os.LookupEnv(k); !exists {
			_ = os.Setenv(k, v)
		}
	}
	return scanner.Err()
}

// Load reads configuration from environment variables and validates required fields.
func Load(dryRunFlag, rssOnlyFlag bool) (*Config, error) {
	dryRun := dryRunFlag || parseBool(os.Getenv("DRY_RUN"))

	tzName := getEnvOrDefault("TIMEZONE", DefaultTimezone)
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return nil, fmt.Errorf("invalid TIMEZONE %q: %w", tzName, err)
	}

	feeds := DefaultRSSFeeds
	if raw := strings.TrimSpace(os.Getenv("RSS_FEEDS")); raw != "" {
		var parsed []string
		for _, part := range strings.Split(raw, ",") {
			if u := strings.TrimSpace(part); u != "" {
				parsed = append(parsed, u)
			}
		}
		if len(parsed) > 0 {
			feeds = parsed
		}
	}

	maxItems, err := parsePositiveIntEnv("MAX_ITEMS_PER_FEED", DefaultMaxItemsPerRSS)
	if err != nil {
		return nil, err
	}

	lookback, err := parsePositiveIntEnv("LOOKBACK_HOURS", DefaultLookbackHours)
	if err != nil {
		return nil, err
	}

	minNewsItems, err := parsePositiveIntEnv("MIN_NEWS_ITEMS", DefaultMinNewsItems)
	if err != nil {
		return nil, err
	}

	maxNewsItems, err := parsePositiveIntEnv("MAX_NEWS_ITEMS", DefaultMaxNewsItems)
	if err != nil {
		return nil, err
	}
	if minNewsItems > maxNewsItems {
		return nil, fmt.Errorf("MIN_NEWS_ITEMS (%d) must not exceed MAX_NEWS_ITEMS (%d)", minNewsItems, maxNewsItems)
	}

	hashtags := DefaultHashtags
	if raw, ok := os.LookupEnv("POST_HASHTAGS"); ok {
		hashtags = strings.TrimSpace(raw)
	}

	anthropicKey := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	if anthropicKey == "" {
		anthropicKey = strings.TrimSpace(os.Getenv("CLAUDE_API_KEY"))
	}
	geminiKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))

	provider := strings.ToLower(strings.TrimSpace(os.Getenv("LLM_PROVIDER")))
	if provider == "" {
		if anthropicKey != "" {
			provider = "claude"
		} else {
			provider = "gemini"
		}
	}

	dataSource := strings.ToLower(strings.TrimSpace(os.Getenv("DATA_SOURCE")))
	if dataSource == "" {
		if rssOnlyFlag {
			dataSource = "rss"
		} else {
			dataSource = DefaultDataSource
		}
	}

	gcpProjectID := getEnvOrDefault("GCP_PROJECT_ID", strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT")))
	firestoreDB := getEnvOrDefault("FIRESTORE_DATABASE_ID", DefaultFirestoreDatabaseID)
	editionID := strings.TrimSpace(os.Getenv("EDITION_ID"))

	cfg := &Config{
		DataSource:          dataSource,
		GCPProjectID:        gcpProjectID,
		FirestoreDatabaseID: firestoreDB,
		EditionID:           editionID,
		LLMProvider:         provider,
		AnthropicAPIKey:     anthropicKey,
		ClaudeModel:         getEnvOrDefault("CLAUDE_MODEL", DefaultClaudeModel),
		GeminiAPIKey:        geminiKey,
		GeminiModel:         getEnvOrDefault("GEMINI_MODEL", DefaultGeminiModel),
		BlueskyHandle:       strings.TrimPrefix(strings.TrimSpace(os.Getenv("BLUESKY_HANDLE")), "@"),
		BlueskyAppPassword:  strings.TrimSpace(os.Getenv("BLUESKY_APP_PASSWORD")),
		BlueskyPDSHost:      strings.TrimRight(getEnvOrDefault("BLUESKY_PDS_HOST", DefaultBlueskyPDSHost), "/"),
		RSSFeeds:            feeds,
		MaxItemsPerFeed:     maxItems,
		LookbackHours:       lookback,
		MinNewsItems:        minNewsItems,
		MaxNewsItems:        maxNewsItems,
		Timezone:            tzName,
		Location:            loc,
		Hashtags:            hashtags,
		DryRun:              dryRun,
	}

	if !rssOnlyFlag {
		switch cfg.DataSource {
		case "firestore":
			if cfg.GCPProjectID == "" {
				return nil, errors.New("GCP_PROJECT_ID (or GOOGLE_CLOUD_PROJECT) is required when DATA_SOURCE=firestore")
			}
		case "rss":
			switch cfg.LLMProvider {
			case "claude":
				if cfg.AnthropicAPIKey == "" {
					return nil, errors.New("ANTHROPIC_API_KEY (or CLAUDE_API_KEY) is required when LLM_PROVIDER=claude")
				}
			case "gemini":
				if cfg.GeminiAPIKey == "" {
					return nil, errors.New("GEMINI_API_KEY is required when LLM_PROVIDER=gemini")
				}
			default:
				return nil, fmt.Errorf("unsupported LLM_PROVIDER %q (supported: claude, gemini)", cfg.LLMProvider)
			}
		default:
			return nil, fmt.Errorf("unsupported DATA_SOURCE %q (supported: firestore, rss)", cfg.DataSource)
		}
	}

	if !rssOnlyFlag && !cfg.DryRun {
		if cfg.BlueskyHandle == "" {
			return nil, errors.New("BLUESKY_HANDLE is required unless DRY_RUN is enabled")
		}
		if cfg.BlueskyAppPassword == "" {
			return nil, errors.New("BLUESKY_APP_PASSWORD is required unless DRY_RUN is enabled")
		}
	}

	return cfg, nil
}

func getEnvOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func parsePositiveIntEnv(key string, fallback int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid %s %q", key, raw)
	}
	return n, nil
}

func parseBool(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
