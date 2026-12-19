// Package images searches public image metadata without fetching media.
package images

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/denysvitali/search-mcp/internal/provider/common"
	"github.com/denysvitali/search-mcp/internal/search"
)

type backend struct{ api common.JSONAPI }

func (b backend) Name() string { return b.api.Name }
func (b backend) Search(ctx context.Context, req search.Request) (search.Response, error) {
	return b.api.Search(ctx, req)
}

func Providers() []search.Provider {
	return []search.Provider{
		backend{common.JSONAPI{
			Name:     "openverse",
			Endpoint: "https://api.openverse.org/v1/images/",
			Client:   common.NewHTTPClient(),
			BuildQuery: func(r search.Request, n int) map[string]string {
				return map[string]string{"q": r.Query, "page_size": strconv.Itoa(min(n, 20)), "mature": "false"}
			},
			Decode: openverse,
		}},
		backend{common.JSONAPI{
			Name:     "commons",
			Endpoint: "https://commons.wikimedia.org/w/api.php",
			Client:   common.NewHTTPClient(),
			BuildQuery: func(r search.Request, n int) map[string]string {
				return map[string]string{
					"action": "query", "format": "json", "formatversion": "2",
					"generator": "search", "gsrsearch": r.Query + " filetype:bitmap",
					"gsrnamespace": "6", "gsrlimit": strconv.Itoa(n),
					"prop": "imageinfo", "iiprop": "url|mime", "iiurlwidth": "320",
				}
			},
			Decode: commons,
		}},
	}
}

func link(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return raw
}

func openverse(data []byte) ([]search.Result, error) {
	var payload struct {
		Results []struct {
			Title, URL, Thumbnail, Creator, License string
			Page                                    string `json:"foreign_landing_url"`
			Version                                 string `json:"license_version"`
		}
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	if payload.Results == nil {
		return nil, errors.New("missing Openverse results")
	}
	rows := make([]search.Result, 0, len(payload.Results))
	for _, r := range payload.Results {
		if link(r.URL) == "" {
			continue
		}
		rows = append(rows, search.Result{
			Title: r.Title, URL: r.URL,
			Thumbnail: link(r.Thumbnail), PageURL: link(r.Page),
			Description: strings.TrimSpace(r.Creator + " " + r.License + " " + r.Version),
		})
	}
	return rows, nil
}

func commons(data []byte) ([]search.Result, error) {
	var payload struct {
		Error         json.RawMessage
		BatchComplete bool
		Query         struct {
			Pages []struct {
				Index     int
				Title     string
				ImageInfo []struct{ URL, ThumbURL, DescriptionURL, Mime string }
			}
		}
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	pages := payload.Query.Pages
	if payload.Error != nil || pages == nil && !payload.BatchComplete {
		return nil, errors.New("invalid Commons response")
	}
	sort.SliceStable(pages, func(i, j int) bool { return pages[i].Index < pages[j].Index })
	rows := make([]search.Result, 0, len(pages))
	for _, p := range pages {
		if len(p.ImageInfo) == 0 {
			continue
		}
		r := p.ImageInfo[0]
		if !strings.HasPrefix(r.Mime, "image/") || link(r.URL) == "" {
			continue
		}
		rows = append(rows, search.Result{
			Title: strings.TrimPrefix(p.Title, "File:"), URL: r.URL,
			Thumbnail: link(r.ThumbURL), PageURL: link(r.DescriptionURL),
		})
	}
	return rows, nil
}
