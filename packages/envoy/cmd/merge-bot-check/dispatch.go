package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/redact"
)

func (c *apiClient) dispatchGet(ctx context.Context, path, repo, day string, dst any) error {
	if c.dispatch == "" {
		return fmt.Errorf("DISPATCH_URL is unset for %s", path)
	}
	query := url.Values{"repo": {repo}, "day": {day}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.dispatch+"/api/v2/merge-bot/"+path+"?"+query.Encode(), nil)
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
		return fmt.Errorf("Dispatch %s: request failed", path)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: HTTP %d", path, resp.StatusCode)
	}
	b, err := io.ReadAll(redact.StreamAnswer(resp, inputLimit))
	if err != nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: response unreadable", path)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: invalid JSON", path)
	}
	return nil
}
