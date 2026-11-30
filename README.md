# Ireland News Bluesky Bot (Go + Claude / Gemini + Cloud Run Jobs)

毎日アイルランド現地時間（`Europe/Dublin`、夏時間自動対応）の午前8時に、アイルランド主要メディアの RSS フィードを取得し、Claude（または Gemini）で重要ニュース 5〜8 件を選別・日本語要約して、**1 記事 = 1 個別投稿 + 外部リンクカード**として Bluesky へ配信するボットです。

## 構成

- **ニュース取得 ([rss.go](internal/rss/rss.go))**: アイルランド在住者の生活に密着した6ソース（Met Éireann 気象警報 / RTÉ Ireland / RTÉ Dublin / BreakingNews.ie Ireland / TheJournal.ie / Dublin Live）の RSS を並列取得・重複排除し、公開時刻が判明している記事は**配信時刻の 12 時間前以降**（`LOOKBACK_HOURS=12`）のみを厳格に対象化
- **選別・日本語要約 ([summarizer.go](internal/llm/summarizer.go))**: Claude (`claude-sonnet-5-5`) / Gemini (`gemini-4-hydrogen`) 切り替え対応（`LLM_PROVIDER=claude|gemini`）。RSS 情報から 5〜8 件を選別し、1 記事ずつ 300 グラフェム / 3,000 バイト以内の日本語要約を生成
- **OGP & サムネイル取得 ([ogp.go](internal/ogp/ogp.go))**: 元記事 URL から OGP メタデータ・サムネイルを取得（1 MB 超の画像は JPEG 縮小、取得失敗時は RSS 情報へ自動フォールバック）
- **Bluesky 投稿 ([bluesky.go](internal/bluesky/bluesky.go))**: AT Protocol (`createSession` / `uploadBlob` / `createRecord`) で個別投稿。日本語ハッシュタグの UTF-8 バイトオフセット Facet と外部リンクカード (`app.bsky.embed.external`) を付与
- **パイプライン制御 ([bot.go](internal/bot/bot.go))**: 取得・要約・OGP・投稿のオーケストレーション
- **プロンプト管理 ([prompts/system.txt](prompts/system.txt), [prompts/user.txt](prompts/user.txt))**: Go の `//go:embed` でバイナリに埋め込み
- **定期実行・CI/CD ([cloudbuild.yaml](cloudbuild.yaml))**: GitHub push で Cloud Build がまず `go vet` / `go test` を実行し、全テスト通過時のみコンテナビルド＆Cloud Run Jobs を自動更新

---

## 開発セットアップ（Pre-Push フック）

テストが通らない状態で誤って push（および Cloud Build 起動）しないよう、リポジトリ付属の `pre-push` フックを有効化してください。

```bash
git config core.hooksPath .githooks
```

---

## ローカルでのテスト方法

### 1. ユニットテスト実行

```bash
go vet ./...
go test -v ./...
```

### 2. RSS 取得のみ確認（APIキー不要）

```bash
go run ./cmd/bot --rss-only
```

### 3. 要約・リンクカード生成までドライラン（Bluesky には投稿しない）

`.env.example` をコピーして `.env` を作成し、`ANTHROPIC_API_KEY`（または Gemini を使う場合は `LLM_PROVIDER=gemini` と `GEMINI_API_KEY`）を設定します。

```bash
cp .env.example .env
# .env を編集して API キーを設定
LLM_PROVIDER=claude go run ./cmd/bot --dry-run
```

### 4. 実際に Bluesky へテスト投稿

`.env` に `BLUESKY_HANDLE` と `BLUESKY_APP_PASSWORD` を設定して実行します。

```bash
go run ./cmd/bot
```

---

## GCP (Cloud Run Jobs) での運用

`main` ブランチへ push すると [cloudbuild.yaml](cloudbuild.yaml) によりユニットテスト通過後にコンテナがビルドされ、`ireland-news-bot`（`europe-west1`）が更新されます。

### 手動実行テスト（Cloud Run 上）

```bash
gcloud run jobs execute ireland-news-bot --region europe-west1 --wait
```
