# search-mcp

Go MCP server and CLI for **general web search**: travel, products, household
questions, news, technical topics, and any other ordinary web query.

```sh
search-mcp search "best time to visit Kyoto in autumn"
search-mcp search "how to remove coffee stains from cotton" --count 5
search-mcp images "red panda" --count 3
search-mcp serve
```

Web searches run through **DuckDuckGo + Yahoo**, with no signup,
API key, or payment. Their HTML results are merged, and if one engine blocks
the request, results from the other are still returned. Scrapers are best effort.
Wikipedia is a last resort when the web engines return no usable hits.
Hacker News, Stack Overflow and Crossref are opt-in.

For a general-web API instead of scraping, you can add a **free Serper or
Tavily key**. Serper supplies Google organic results; Tavily supports general
web searches with a recurring free allowance. See the setup below.

Provider implementations live in dedicated packages under `internal/provider/`
(`duckduckgo`, `bing`, `google`, `marginalia`, `mojeek`, `wikipedia`, `yahoo`,
`hackernews`, `stackexchange`, `crossref`, `brave`, `searxng`, `kagi`, `exa`,
`serper`, and `tavily`). Each package implements `search.Provider` and registers
its constructor from `init()`; the command imports the packages for
registration and builds only the providers enabled by configuration.

## Docker

Pull the latest successful build of `main` and run the MCP server over stdio.

```sh
docker run --pull=always --rm -i ghcr.io/denysvitali/search-mcp:main
```

The image supports Linux on amd64 and arm64. Use `latest` for stable releases
or pin a digest for reproducible deployments.

## Providers

### Free/keyless providers

By default `duckduckgo` and `yahoo` run in parallel. Wikipedia receives the query only if no usable results survive, including after domain filtering. Setting `--providers` explicitly disables this automatic fallback. No API key or subscription is required. Change the set with `--providers` (or `SEARCH_MCP_PROVIDERS`), e.g.
`--providers duckduckgo,yahoo`.

- `duckduckgo`: scrapes `https://html.duckduckgo.com/html/` (the same endpoint the DuckDuckGo web UI uses). DDG aggressively rate-limits datacenter IPs and serves an anomaly/captcha page after a few requests; the provider detects this and reports it as blocked so the search falls back. Its HTML endpoint returns about ten results per page and its next-page cursor is bot-gated, so it does not paginate.
- `bing`: scrapes Bing's browser-facing HTML results page, unwraps Bing click redirects, maps country/language/safe-search/freshness filters, and pages up to three pages. Include it explicitly in `--providers` to search it alongside the other engines. The provider rejects obviously unrelated results as a block instead of merging them into the answer.
- `google`: scrapes Google's browser-facing HTML results page, including `/url` click redirects and common snippets. It is **opt-in** because Google challenges hosted/datacenter IPs more aggressively: enable it with `--providers duckduckgo,bing,google,yahoo` when it works well from your network.
- `yahoo`: scrapes Yahoo's public HTML results. Tracking links are unwrapped to their destination URLs, snippet date prefixes (including relative ages such as "15 hours ago", resolved to a UTC date) are lifted into `published`, and it pages via the `b` offset (up to three pages) to satisfy larger `count` values. `--freshness day|week|month` maps to Yahoo's time filter (there is no past-year window), and `--language` also sets a matching `Accept-Language`.
- `marginalia`: uses the public keyless JSON endpoint `https://api.marginalia.nu/public/search` as an optional independent fallback. It favours small, text-heavy, non-SEO-optimised sites and returns twenty results in one call.
- `wikipedia`: uses Wikipedia's public MediaWiki search API, with no key. It is useful for encyclopedic topics and supports `language` by searching that language's Wikipedia. Use `--providers duckduckgo,yahoo,wikipedia` to include it in the initial search. By default it only runs as a fallback. Its encyclopedia index has limited coverage of recent news.
- `mojeek`: scrapes `https://www.mojeek.com/search`. **Not enabled by default** — Mojeek currently answers datacenter IPs with an HTTP 200 captcha page regardless of User-Agent, so it costs a round trip while returning nothing. Re-enable it with `--providers duckduckgo,yahoo,mojeek` if your IP is served normally.

### General web with a free API key

- **Serper (`serper`)** returns Google's organic web results as structured JSON. [Create a free account without a credit card](https://serper.dev/signup), then set `SEARCH_MCP_SERPER_API_KEY`. Free signup credits are finite; consult your dashboard for the current allowance. The provider makes one search request, without automatically paging or buying credits. Country (`gl`), language (`hl`), and day/week/month/year freshness are supported. Safe-search is not mapped by this integration.
- **Tavily (`tavily`)** offers [1,000 free credits monthly with no credit card required](https://docs.tavily.com/documentation/api-credits). Set `SEARCH_MCP_TAVILY_API_KEY`. This integration uses `topic=general`, `search_depth=basic` (one credit), and `auto_parameters=false`; it does not request generated answers or raw-page extraction. It supports relative freshness, language, and safe-search, and caps results at 20 to match the API limit.

```sh
# Set either key in your shell/config; no subscription is required to start.
export SEARCH_MCP_SERPER_API_KEY='your-free-key'
search-mcp search "quiet dishwasher reviews" --provider serper
# Or use the recurring free allowance:
export SEARCH_MCP_TAVILY_API_KEY='your-free-key'
search-mcp search "James Webb telescope discoveries" --provider tavily
```

### Keeping API costs low

For a free first attempt, leave the provider unset. DuckDuckGo and Yahoo run
in parallel. If neither returns usable hits after filtering, the server tries
configured keyed APIs one by one in this order — Brave, Kagi, Exa, Serper and
Tavily. It stops at the first usable result set. Wikipedia remains the last
resort with the default keyless list. Retries and pagination can still use
additional credits.

For a single paid backup, set only `SEARCH_MCP_BRAVE_API_KEY` in the server
environment. To prefer DuckDuckGo on each query, set
`SEARCH_MCP_PROVIDER=duckduckgo`. The response identifies which service
actually returned the results. A named API such as `--provider brave` runs
first. Use `--paid-fanout` or `SEARCH_MCP_PAID_FANOUT=true` to include all
configured APIs in the initial parallel search.

A challenge pauses the affected provider immediately for the breaker cooldown
(default 30 seconds). The next request after cooldown tests recovery. A
`Retry-After` that exceeds the request budget triggers immediate fallback
and can extend the pause up to 24 hours. This state lives in the server process.

### Existing optional API integrations (enabled only when configured)

- `brave`: uses Brave Search API. Set `SEARCH_MCP_BRAVE_API_KEY` or `--brave-api-key`. `count` is clamped to Brave's maximum of 20; larger requests page via `offset`.
- `searxng`: uses a SearXNG instance's JSON API. Set `SEARCH_MCP_SEARXNG_URL` or `--searxng-url`. The instance must have `format=json` enabled.
- `kagi`: uses Kagi Search API. Set `SEARCH_MCP_KAGI_API_KEY` or `--kagi-api-key`.
- `exa`: uses Exa Search API. Set `SEARCH_MCP_EXA_API_KEY` or `--exa-api-key`.

The HTML providers are scrapers fighting anti-bot systems, so treat them as
best effort: expect roughly ten results per page and occasional blocks. The
service fans out by default, detects soft challenge pages, skips failed
providers, and reports them in `degraded`. The existing keyed providers are
optional compatibility integrations; with no API keys configured, the default
free path never calls them.

### Free specialist APIs (no signup or key)

These are opt-in because their indexes cover specific subjects. Enable them
with `--providers`; both CLI and MCP use the same configuration.

- `hackernews`: [Algolia HN Search](https://hn.algolia.com/api), ranked by relevance with points and discussion counts. Links point to the original article, or the HN discussion for self-posts. `published` is the HN submission date, not necessarily the article's publication date.
- `stackexchange`: [Stack Overflow advanced search](https://api.stackexchange.com/docs/advanced-search), ranked by relevance, with readable question excerpts, answer counts, and accepted-answer indicators. The provider respects response `backoff` and quota exhaustion. Public use is subject to the shared IP quota and [API throttles](https://api.stackexchange.com/docs/throttle).
- `crossref`: [Crossref's public REST API](https://www.crossref.org/documentation/retrieve-metadata/rest-api/), searching journal articles, conference papers, and preprints by title/author (excluding standalone figure/component records), and returning DOI links, authors, venues, publication dates, and abstracts when supplied. Metadata search is free; the linked publisher's full text may be paywalled. Abstract and date coverage varies by publisher.

All three support `freshness`: `pd`/`pw`/`pm`/`py` (or `hour`, `day`, `week`,
`month`, `year`). Crossref applies dates at day precision. Country, language,
and safe-search settings do not apply to these specialist indexes. Public
services still impose quotas and can fail; normal timeout, retry, caching,
and fallback behavior applies.

```sh
# Technical articles and Q&A, with general web coverage:
search-mcp search "Go context cancellation" --providers duckduckgo,yahoo,hackernews,stackexchange
# Papers by bibliographic query:
search-mcp search "Vaswani attention transformer" --providers crossref
# Run MCP with the free technical providers:
search-mcp serve --providers duckduckgo,yahoo,hackernews,stackexchange
```

## Usage

```sh
go run . search "best time to visit Kyoto in autumn"            # general web, free by default
go run . search "model context protocol" --provider duckduckgo  # one provider, with fallback
go run . search "coffee stain removal cotton" --count 5
go run . search "Go concurrency" --include-domains go.dev,pkg.go.dev --count 5
go run . search "distributed tracing" --exclude-domains pinterest.com --max-per-host 2
go run . read https://github.com/golang/go/issues/64876
go run . serve
```

Config can be set with flags, environment variables prefixed with `SEARCH_MCP_`, or `search-mcp.yaml` in `$HOME/.config/search-mcp/` (pass `--config` to point elsewhere; the current directory is deliberately not searched).

Useful settings:

```yaml
paid_fanout: false
provider: ""            # "" or "all" fans out; a name selects one provider
providers:              # keyless providers to enable
  - duckduckgo
  - yahoo
  # Free technical/research indexes (no keys):
  # - hackernews
  # - stackexchange
  # - crossref
  # Add bing or wikipedia for your use case:
  # - bing
  # - wikipedia
  # Add google when it is reachable from your network:
  # - google
brave_api_key: ""
brave_endpoint: ""
searxng_url: ""
kagi_api_key: ""
exa_api_key: ""
tavily_api_key: ""
serper_api_key: ""
serper_endpoint: ""
include_domains: []     # search result filter, includes subdomains
exclude_domains: []     # search result filter, exclusions win
max_per_host: 0         # set to 2 for source diversity; 0 disables
duckduckgo_endpoint: ""
bing_endpoint: ""
google_endpoint: ""
marginalia_endpoint: ""
mojeek_endpoint: ""
wikipedia_endpoint: ""
yahoo_endpoint: ""
hackernews_endpoint: ""
stackexchange_endpoint: ""
crossref_endpoint: ""
rate_rps: 1
rate_burst: 2
provider_timeout: 8s
search_timeout: 30s
batch_timeout: 60s
read_timeout: 30s
retry_max_attempts: 3
retry_base_delay: 200ms
breaker_threshold: 2
breaker_cooldown: 30s
cache_ttl: 5m
web_cache_ttl: 15m
web_cache_dir: ""
allow_domains: []
block_domains: []
log_level: info
http_token: ""          # required when --http binds beyond loopback
otel: false
otel_exporter: stdout
otel_endpoint: ""
```

## Result quality and source selection

CLI, MCP `search`, and MCP `search_batch` use the same result pipeline:

- Reciprocal rank fusion rewards agreement between providers. Repeated URLs
  within one provider count once, including tracking-parameter variants.
- Searches retrieve at least ten candidates per provider before returning the
  requested count, so even `count=1` can find agreement below the first rank.
  Domain filters or a host limit expand this to up to three times the requested
  count, capped at 50 candidates per provider. Individual backend limits still
  apply. This can increase pagination/API usage; the unfiltered default count of
  ten still requests ten candidates.
- Missing titles fall back to URLs; duplicate hits contribute the longest
  available snippet and fill missing titles and publication dates. Invalid URLs
  are removed in both single-provider and merged searches. CLI output shows each
  result's provider sources and publication date when supplied.
- `--include-domains`, `--exclude-domains`, and `--max-per-host` select sources
  after retrieval and ranking, before the final count limit. Use hostnames such
  as `go.dev`, without a scheme, path, or wildcard. Domain rules include
  subdomains, exclusions win, and `www.` variants share the same host limit.
  Other subdomains count separately. These are local result filters, so they
  may return fewer results and do not constrain which services receive the query.
  Use a provider-supported `site:` query when you need upstream site targeting.

MCP uses `include_domains`/`exclude_domains` arrays and `max_per_host`:

```json
{"query":"Go concurrency","include_domains":["go.dev","pkg.go.dev"],"max_per_host":2,"count":5}
```

Omitted MCP options inherit configuration; explicit empty domain arrays clear
configured filters, and `max_per_host: 0` disables a configured host limit.
Search filters are separate from `allow_domains`/`block_domains`, which control
what the page reader can fetch. Result counts are best effort (default 10,
maximum 50); negative counts or host limits are rejected.

## Reliability

Every provider here fails independently and often, so the defaults are built
around surviving that:

- **Fan-out by default.** With no `--provider`, a query goes to the primary providers in parallel and the rankings are merged with reciprocal rank fusion, deduplicating by normalized URL. Providers that fail are reported in the response's `degraded` list rather than silently thinning the results, so a short result set is never mistaken for a healthy one. Results are cached in memory for `cache_ttl` to keep the extra load down. The default set remains free and keyless.
- **Fallback on any failure.** When you do name a provider, a failure of any kind — anti-bot block, rate limit, open circuit breaker, upstream 5xx, transport error, markup parse failure — moves on to the next provider. Successful fallback responses preserve earlier provider failures in `degraded`. Only caller cancellation stops the chain. If every provider fails, the error names each one and its own reason.
- **Soft blocks are real errors.** Providers detect challenge pages served with a 2xx status, and treat a missing results container as a block too. That way a captcha or a change to upstream markup surfaces as an error and trips the circuit breaker, instead of masquerading as "no results found".
- **Per-provider decorators.** Transient failures are retried with exponential backoff up to `retry_max_attempts`; repeated failures trip a per-provider circuit breaker (`breaker_threshold` / `breaker_cooldown`); successful responses are cached when `cache_ttl > 0`. Concurrent identical requests share upstream work while caching is enabled. Cache hits and open circuits consume no provider tokens.

## Image search

Run `search-mcp images "red panda" --count 3` for JSON or call the MCP tool
`image_search` with `{"query":"red panda","count":3}`. The default is 10
results, capped at 50. Image queries go to Openverse and Wikimedia Commons
independently of the web provider list. Each result has a direct `url` and,
when available, a `thumbnail` and a `page_url` for checking attribution and
license terms. The server returns metadata only. Openverse excludes mature
results, but Commons has no equivalent filter. Web safe-search settings do
not apply to images.

## MCP tools

- `search` — run a query, fanning out across providers by default. `count` is best effort: free HTML backends carry roughly ten results per page and at most three pages. Supports domain filters and per-host limits. The response includes `degraded` when a provider was unavailable, including during fallback.
- `image_search` — find images and source pages using the image providers above.
- `search_batch` — run up to ten queries in parallel; returns an ordered `items` array with exactly one `{query, response}` or `{query, error}` entry per input query, including duplicates. Legacy `responses`/`errors` fields are retained for older clients, but the map cannot preserve duplicate query strings.
- `web_read` — fetch a URL and return Markdown, with `max_length`/`start_index` for chunked reads, `query` to grep within the page, and `links` to list its links. Several hosts are pulled through their native APIs and rendered as structured Markdown: GitHub repos / issues / pull-requests / blobs, GitLab issues and merge requests, Gerrit changes, Gitiles trees and blobs, Reddit comment threads, Hacker News items, Lobsters stories, Stack Overflow questions, Wikipedia articles, arXiv abstracts, pkg.go.dev packages, and YouTube videos with public transcripts. Everything else is fetched as HTML and converted via `html-to-markdown`, with RSS/Atom, JSON and PDF handled by content type.
- `read_pdf` — fetch a PDF and return selected page ranges or case-insensitive search matches with page numbers and optional line context. It never returns PDF bytes.

Reader pagination applies to page content, query matches, and link lists. An
explicit `context: 0` returns matching lines only; omitted context defaults to two
lines. Match and page limits report truncation. Relative links resolve against the
final redirect URL and HTML `base`. arXiv PDF URLs return full document text;
arXiv abstract URLs return metadata and the abstract. PDFs without extractable
text report that OCR may be needed.

Reader downloads are limited to 10 MiB and PDF page counts to 10,000. Oversized
documents and recognized access/challenge pages return errors. Rendered pages are
cached within both a 256-entry limit and a 32 MiB content budget. Two-column PDF
prose is detected heuristically; complex layouts and image-only scans remain
limited. See the [live MCP audit](docs/audit-2026-10-01.md) for findings, regression
coverage, provider observations, and the optional reproducible audit command.

- `provider_status` — report each provider's health: whether it is usable, its circuit-breaker state, consecutive failures, cooldown remaining, the last error, and rate-limit headroom.

`serve` speaks MCP over stdio by default; `--http <addr>` serves the streamable HTTP transport instead. Loopback HTTP listeners are allowed without authentication. A non-loopback listener such as `:8080` or `0.0.0.0:8080` requires `--http-token TOKEN`; clients can send `Authorization: Bearer TOKEN` (or `X-Search-MCP-Token`). Request bodies are capped at 1 MiB.

Set `--otel --otel-exporter otlp` to export traces and metrics through the OpenTelemetry OTLP HTTP exporters. Standard OTEL environment variables such as `OTEL_EXPORTER_OTLP_ENDPOINT` are honored by the exporter packages.
