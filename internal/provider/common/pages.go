package common

import (
	"context"
	"time"

	"github.com/denysvitali/search-mcp/internal/search"
)

// Pages keeps partial results when a later page fails. Set FullSize only
// when a short page reliably indicates the end of the result set.
type Pages struct {
	Limit, FullSize int
	Delay           time.Duration
	Fetch           func(context.Context, search.Request, int) ([]search.Result, error)
}

func (p Pages) Search(ctx context.Context, name string, req search.Request) (search.Response, error) {
	if req.Count <= 0 {
		req.Count = 10
	}
	out := search.Response{Provider: name, Query: req.Query}
	seen := make(map[string]bool)
	for page := 0; page < p.Limit; page++ {
		if page > 0 && p.Delay > 0 {
			select {
			case <-ctx.Done():
				return search.Response{}, ctx.Err()
			case <-time.After(p.Delay):
			}
		}
		rows, err := p.Fetch(ctx, req, page)
		if err != nil {
			if len(out.Results) > 0 {
				break
			}
			return search.Response{}, err
		}
		for _, row := range rows {
			key := search.NormalizeResultURL(row.URL)
			if seen[key] {
				continue
			}
			seen[key] = true
			out.Results = append(out.Results, row)
			if len(out.Results) >= req.Count {
				return out, nil
			}
		}
		if len(rows) == 0 || len(rows) < p.FullSize {
			break
		}
	}
	return out, nil
}
