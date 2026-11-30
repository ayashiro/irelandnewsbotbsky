# Project Guide & Coding Standards (`news_bot`)

アイルランド主要メディアの RSS フィードを取得し、LLM（Claude / Gemini）で日本語要約したうえで、**1 記事 = 1 個別投稿 + 外部リンクカード（`app.bsky.embed.external`）**として Bluesky へ配信する Go 製ボットです。

---

## コーディング規約（Go）

参考: [Effective Go](https://go.dev/doc/effective_go) / [Google Go Style Guide](https://google.github.io/styleguide/go/)

### 共通原則
- **可読性優先**: 短いトリッキーなコードより、意図が明確で読みやすいコードを書く。
- **命名**: 役割が分かる意味のある名前を付ける。曖昧な略語は避ける（`id`, `url`, `ctx`, `err` など慣用的なものは可）。
- **単一責任**: 関数・構造体・パッケージは小さく保ち、1 つの責務に集中させる。
- **コメント**: 「何をしているか（What）」ではなく「なぜそうしているか（Why）」を書く。自明なコメントは書かない。
- **エラー処理**: エラーを握りつぶさない。適切なコンテキストを添えて伝播または処理する。
- **不要コードの排除**: 未使用の import、変数、デバッグ用ログ、コメントアウトされたコードを残さない。

### Go 固有ルール
- **フォーマット**: すべてのコードは `gofmt` でフォーマットする（インデントはタブ）。
- **命名規則**:
  - `MixedCaps` / `mixedCaps` を使用し、アンダースコアは使わない（`*_test.go` 等を除く）。
  - 公開シンボルは大文字始まり、非公開は小文字始まり。
  - 頭字語は大文字を統一する（例: `URL`, `HTTPClient`, `DID`, `OGP`, `RSSFeeds`）。
  - パッケージ名は短く小文字の単数形（`rss`, `llm`, `ogp`, `bluesky`, `bot`, `config`）。`util` / `common` は避ける。
  - レシーバ名は型名から取った 1〜2 文字の短い名前にし、全メソッドで統一する（`this` / `self` は使わない）。
- **エラー処理**:
  - エラーは必ずチェックし、無視しない。
  - ラップする際は `fmt.Errorf("context: %w", err)` を使う。
  - 通常のエラー処理に `panic` を使わない。
- **設計・イディオム**:
  - インターフェースは小さく保ち、実装側ではなく**利用側（consumer）**で定義する（例: `internal/bot/bot.go`）。
  - `context.Context` は常に第 1 引数（`ctx context.Context`）として渡し、構造体に保持しない。
  - 早期リターン（ガード節）でネストを浅く保つ。
  - goroutine を起動する際は終了条件（`sync.WaitGroup`・キャンセル等）を明確にし、リークを防ぐ。
- **コメント**:
  - 公開されるパッケージ・型・関数・定数には、識別子名から始まる doc コメントを付ける。
- **標準ライブラリ優先**: 不要な外部依存を増やさず、可能な限り Go 標準ライブラリで実装する。

---

## プロジェクト固有ルール

- **パッケージ構成**:
  - `cmd/bot`: CLI エントリーポイントのみ（ロジックは `internal/bot` へ委譲）。
  - `internal/config`: 環境変数・`.env` 読み込みとバリデーション（`LOOKBACK_HOURS=12`, `MIN_NEWS_ITEMS=5`, `MAX_NEWS_ITEMS=8` 等）。
  - `internal/rss`: RSS 2.0 並列取得・重複排除・期間フィルタ（公開時刻が判明している記事は `LOOKBACK_HOURS` 以内を厳格に適用）。
  - `internal/llm`: Claude / Gemini クライアントおよび記事選別・個別日本語要約。
  - `internal/ogp`: 元記事 URL からの OGP メタデータ抽出とサムネイル取得・圧縮（1 MB 上限対応）。
  - `internal/bluesky`: AT Protocol (`createSession`, `uploadBlob`, `createRecord`) と外部リンクカード・ハッシュタグ Facet 生成。
  - `internal/bot`: 全体のパイプライン制御（consumer 側インターフェース経由で単体テスト可能に保つ）。
  - `prompts/`: `//go:embed` で埋め込む LLM プロンプト（`system.txt`, `user.txt`）。
- **Bluesky 制約の厳守**:
  - 1 投稿は **300 グラフェム以内** かつ **3,000 UTF-8 バイト以内** をコード側でも必ず保証する。
  - URL は自動短縮されないため、本文には URL を入れず **外部リンクカード（`app.bsky.embed.external`）** で添付する。
  - リンクカードのサムネイルは **1,000,000 バイト（1 MB）以内** に収め、OGP / 画像取得失敗時も RSS 情報フォールバックで投稿を継続する。
- **テスト・品質ゲート**:
  - 変更を加えたら必ず `gofmt`、`go vet ./...`、`go test -count=1 ./...` を実行してすべてパスさせる。
  - ローカルでは `.githooks/pre-push`（`git config core.hooksPath .githooks`）により、テスト失敗時は `git push` をブロックする。
  - CI/CD（`cloudbuild.yaml`）の先頭ステップでも `go vet` / `go test` を実行し、失敗時は Docker ビルドおよび Cloud Run Jobs デプロイを行わない。
