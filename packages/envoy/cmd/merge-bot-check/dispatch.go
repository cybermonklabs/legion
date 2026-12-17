package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

func (c *apiClient) dispatchGet(ctx context.Context, path, repo, day string, dst any) error {
	return c.dispatchRead(ctx, "merge-bot/"+path, url.Values{"repo": {repo}, "day": {day}}, dst)
}

// dispatchRead reads GET /api/v2/<path>?<query> into dst. Its errors name a merge-bot read by its
// path below merge-bot/, as its subcommand names it, and any other read by its path.
func (c *apiClient) dispatchRead(ctx context.Context, path string, query url.Values, dst any) error {
	name := strings.TrimPrefix(path, "merge-bot/")
	if c.dispatch == "" {
		return fmt.Errorf("DISPATCH_URL is unset for %s", name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.dispatch+"/api/v2/"+path+"?"+query.Encode(), nil)
	if err != nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch URL is invalid")
	}
	if c.dispatchToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.dispatchToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: request failed", name)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: HTTP %d", name, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: response unreadable", name)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: invalid JSON", name)
	}
	return nil
}
