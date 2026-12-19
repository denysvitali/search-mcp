package duckduckgo

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/denysvitali/search-mcp/internal/htmlutil"
	"github.com/denysvitali/search-mcp/internal/provider"
	"github.com/denysvitali/search-mcp/internal/provider/common"
	"github.com/denysvitali/search-mcp/internal/search"
	"golang.org/x/net/html"
)

func init() {
	provider.Register("duckduckgo", func(_, endpoint string) (search.Provider, error) {
		return NewDuckDuckGo(endpoint), nil
	})
}

const (
	duckDuckGoEndpoint  = "https://html.duckduckgo.com/html/"
	duckDuckGoUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36"
)

type DuckDuckGo struct {
	endpoint string
	client   *http.Client
}

var _ provider.Provider = (*DuckDuckGo)(nil)

func NewDuckDuckGo(endpoint ...string) *DuckDuckGo {
	target := duckDuckGoEndpoint
	if len(endpoint) > 0 && endpoint[0] != "" {
		target = endpoint[0]
	}
	return &DuckDuckGo{endpoint: target, client: common.NewHTTPClient()}
}

func (d *DuckDuckGo) Name() string {
	return "duckduckgo"
}

func (d *DuckDuckGo) Search(ctx context.Context, req search.Request) (search.Response, error) {
	form := url.Values{}
	form.Set("q", req.Query)
	form.Set("b", "")
	if region := duckRegion(req.Country, req.Language); region != "" {
		form.Set("kl", region)
	}
	if df := duckFreshness(req.Freshness); df != "" {
		form.Set("df", df)
	}
	if kp := duckSafeSearch(req.SafeSearch); kp != "" {
		form.Set("kp", kp)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return search.Response{}, err
	}
	for k, v := range duckDuckGoHeaders() {
		httpReq.Header.Set(k, v)
	}
	common.ApplyExtraHeaders(httpReq, req)

	resp, err := d.client.Do(httpReq)
	if err != nil {
		return search.Response{}, fmt.Errorf("duckduckgo request: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusForbidden:
		return search.Response{}, fmt.Errorf("duckduckgo returned http 403; request blocked by upstream: %w", provider.ErrBlocked)
	case http.StatusTooManyRequests:
		return search.Response{}, fmt.Errorf("duckduckgo returned http 429: %w", search.NewRateLimitedError(resp.Header))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return search.Response{}, fmt.Errorf("duckduckgo search failed: status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(common.LimitedBody(resp.Body))
	if err != nil {
		return search.Response{}, fmt.Errorf("read duckduckgo response: %w", err)
	}
	if resp.StatusCode == http.StatusAccepted && common.IsChallengePage(body) {
		return search.Response{}, common.ErrChallenge(d.Name())
	}
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return search.Response{}, fmt.Errorf("parse duckduckgo html: %w", err)
	}

	count := req.Count
	if count <= 0 {
		count = 10
	}
	results, found := extractDuckResults(doc, count)
	// Queries and snippets can quote challenge text. Valid organic rows
	// are stronger evidence than a substring anywhere in the response.
	if len(results) == 0 && common.IsChallengePage(body) {
		return search.Response{}, common.ErrChallenge(d.Name())
	}
	if !found {
		// A genuine zero-match query still renders div.results with a "No results
		// found" notice, so a missing container means an unrecognised block or
		// markup drift rather than an empty result set.
		return search.Response{}, common.ErrMissingResultsContainer("duckduckgo", "div.results")
	}

	return search.Response{Query: req.Query, Provider: d.Name(), Results: results}, nil
}

func duckDuckGoHeaders() map[string]string {
	return map[string]string{
		"User-Agent":                duckDuckGoUserAgent,
		"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
		"Accept-Language":           "en-US,en;q=0.9",
		"Content-Type":              "application/x-www-form-urlencoded",
		"Origin":                    "https://html.duckduckgo.com",
		"Referer":                   "https://html.duckduckgo.com/",
		"sec-ch-ua":                 `"Chromium";v="147", "Not.A/Brand";v="8"`,
		"sec-ch-ua-mobile":          "?0",
		"sec-ch-ua-platform":        `"Linux"`,
		"sec-fetch-dest":            "document",
		"sec-fetch-mode":            "navigate",
		"sec-fetch-site":            "same-origin",
		"sec-fetch-user":            "?1",
		"upgrade-insecure-requests": "1",
	}
}

// duckSafeSearch maps the request's safe-search mode onto DuckDuckGo's kp
// parameter (-2 off, -1 moderate, 1 strict). Without it the request carried no
// safe-search preference at all and always got the endpoint's default.
func duckSafeSearch(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "off", "0", "none":
		return "-2"
	case "moderate", "1", "medium":
		return "-1"
	case "strict", "2", "on", "high":
		return "1"
	}
	return ""
}

// duckRegion builds DuckDuckGo's kl region code, which is "<language>-<country>"
// — for example "en-uk" or the worldwide default "wt-wt".
func duckRegion(country, language string) string {
	country = strings.ToLower(strings.TrimSpace(country))
	language = strings.ToLower(strings.TrimSpace(language))
	switch {
	case country != "" && language != "":
		return language + "-" + country
	case country != "":
		// A bare country needs a language half. "en" is the safe partner; the
		// previous "us-" prefix produced nonsense like "us-us", which DuckDuckGo
		// does not recognise as a region.
		return "en-" + country
	case language != "":
		// A bare language means "this language, anywhere": wt is DuckDuckGo's
		// worldwide region.
		return language + "-wt"
	}
	return ""
}

func duckFreshness(freshness string) string {
	switch strings.ToLower(strings.TrimSpace(freshness)) {
	case "day", "d", "pd":
		return "d"
	case "week", "w", "pw":
		return "w"
	case "month", "m", "pm":
		return "m"
	case "year", "y", "py":
		return "y"
	}
	return ""
}

// extractDuckResults parses the result rows and reports whether the page's
// results container was present at all. The second return value distinguishes
// "this query matched nothing" from "this is not a result page".
func extractDuckResults(root *html.Node, limit int) ([]search.Result, bool) {
	container := htmlutil.FindElement(root, func(n *html.Node) bool {
		return n.Data == "div" && htmlutil.HasClass(n, "results")
	})
	if container == nil {
		return nil, false
	}

	results := make([]search.Result, 0, limit)
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if len(results) >= limit {
			return
		}
		if n.Type == html.ElementNode && n.Data == "div" && htmlutil.HasClass(n, "result__body") {
			if r, ok := parseDuckResult(n); ok {
				results = append(results, r)
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(container)
	return results, true
}

func parseDuckResult(node *html.Node) (search.Result, bool) {
	titleAnchor := htmlutil.FindElement(node, func(n *html.Node) bool {
		return n.Data == "a" && htmlutil.HasClass(n, "result__a")
	})
	if titleAnchor == nil {
		return search.Result{}, false
	}
	href := unwrapDuckURL(htmlutil.Attr(titleAnchor, "href"))
	if href == "" || strings.HasPrefix(href, "https://duckduckgo.com/y.js") {
		return search.Result{}, false
	}
	title := strings.TrimSpace(htmlutil.TextContent(titleAnchor))
	if title == "" {
		return search.Result{}, false
	}

	snippetNode := htmlutil.FindElement(node, func(n *html.Node) bool {
		return n.Data == "a" && htmlutil.HasClass(n, "result__snippet")
	})
	var snippet string
	if snippetNode != nil {
		snippet = strings.TrimSpace(htmlutil.TextContent(snippetNode))
	} else if div := htmlutil.FindElement(node, func(n *html.Node) bool {
		return n.Data == "div" && htmlutil.HasClass(n, "result__snippet")
	}); div != nil {
		snippet = strings.TrimSpace(htmlutil.TextContent(div))
	}

	// DuckDuckGo prefixes dated results' snippets with the publication date
	// rather than exposing it as a field; lift it into Published.
	published, snippet := search.SplitPublished(snippet)

	return search.Result{
		Title:       title,
		URL:         href,
		Description: snippet,
		Source:      "duckduckgo",
		Published:   published,
	}, true
}

func unwrapDuckURL(href string) string {
	if href == "" {
		return ""
	}
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	}
	u, err := url.Parse(href)
	if err != nil {
		return href
	}
	host := strings.ToLower(u.Hostname())
	if (host == "duckduckgo.com" || strings.HasSuffix(host, ".duckduckgo.com") || strings.HasPrefix(href, "/l/")) && strings.HasPrefix(u.Path, "/l/") {
		if uddg := u.Query().Get("uddg"); uddg != "" {
			// Query already decoded the wrapper. Decoding twice corrupts
			// literal plus signs and escaped path separators in the target.
			return uddg
		}
	}
	return href
}
