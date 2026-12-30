package clikit

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/spf13/cobra"
)

// CompleteRead adapts one GET request to Cobra completion. The request builder must use
// the program's configured server and an existing credential, and it must never prompt.
// A HTTP error, redirect or timeout yields no candidates.
func CompleteRead(settings *Settings, client *http.Client, request func(context.Context, string) (*http.Request, error), decode func([]byte) ([]string, error)) cobra.CompletionFunc {
	boundedClient := *client
	boundedClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return func(cmd *cobra.Command, _ []string, prefix string) ([]string, cobra.ShellCompDirective) {
		settings.endParsing()
		ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
		defer cancel()
		answers := make(chan []string, 1)
		go func() {
			answers <- readCandidates(ctx, &boundedClient, request, decode, prefix)
		}()
		select {
		case values := <-answers:
			return values, cobra.ShellCompDirectiveNoFileComp
		case <-ctx.Done():
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
	}
}

func readCandidates(ctx context.Context, client *http.Client, request func(context.Context, string) (*http.Request, error), decode func([]byte) ([]string, error), prefix string) []string {
	req, err := request(ctx, prefix)
	if err != nil || req == nil || req.Method != http.MethodGet || req.Body != nil || ctx.Err() != nil {
		return nil
	}
	req = req.Clone(ctx)
	query := req.URL.Query()
	query.Set("limit", "20")
	req.URL.RawQuery = query.Encode()
	response, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil
	}
	values, err := decode(body)
	if err != nil {
		return nil
	}
	return values[:min(len(values), 20)]
}
