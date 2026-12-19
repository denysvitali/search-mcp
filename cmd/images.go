package cmd

import (
	"context"
	"encoding/json"

	"github.com/denysvitali/search-mcp/internal/provider/images"
	"github.com/denysvitali/search-mcp/internal/search"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

type imageArgs struct {
	Query string `json:"query" jsonschema:"Image search terms"`
	Count *int   `json:"count,omitempty" jsonschema:"Maximum images to return (up to 50)"`
}

func imageSearch(ctx context.Context, svc *search.Service, args imageArgs) (search.Response, error) {
	ctx, cancel := withConfiguredTimeout(ctx, viper.GetDuration("search_timeout"))
	defer cancel()
	return svc.Search(ctx, search.Request{Query: args.Query, Count: intOrDefault(args.Count, viper.GetInt("count"))})
}

func registerImageSearch(s *mcp.Server) {
	svc, setupErr := buildService(newLogger(), images.Providers(), nil)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "image_search",
		Description: "Find images on Wikimedia Commons and Openverse. Returns direct URLs, previews and source pages when available. Verify licenses on source pages. No guaranteed safe search.",
		Annotations: readOnlyOpenWorld(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args imageArgs) (*mcp.CallToolResult, search.Response, error) {
		if setupErr != nil {
			return nil, search.Response{}, setupErr
		}
		resp, err := imageSearch(ctx, svc, args)
		if err != nil {
			return nil, search.Response{}, err
		}
		return structuredResult(), resp, nil
	})
}

func init() {
	var count int
	cmd := &cobra.Command{
		Use:   "images QUERY",
		Short: "Find images and source pages (JSON)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := buildService(newLogger(), images.Providers(), nil)
			if err != nil {
				return err
			}
			resp, err := imageSearch(cmd.Context(), svc, imageArgs{Query: args[0], Count: &count})
			if err != nil {
				return err
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(resp)
		},
	}
	cmd.Flags().IntVar(&count, "count", 10, "maximum images")
	rootCmd.AddCommand(cmd)
}
