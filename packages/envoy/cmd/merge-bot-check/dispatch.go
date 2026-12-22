package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

func (c *apiClient) dispatchGet(ctx context.Context, path, repo, day string, dst any) error {
	return c.dispatchRead(ctx, "merge-bot/"+path, url.Values{"repo": {repo}, "day": {day}}, dst)
}

// dispatchRead reads GET /api/v2/<path>?<query> into dst. Its errors name the read by that path.
func (c *apiClient) dispatchRead(ctx context.Context, path string, query url.Values, dst any) error {
	return c.dispatchAnswer(ctx, "/api/v2/"+path, path, query, func(body io.Reader) error {
		b, err := io.ReadAll(io.LimitReader(body, inputLimit+1))
		if err != nil || len(b) > inputLimit {
			//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
			return fmt.Errorf("Dispatch %s: response unreadable", path)
		}
		if err := json.Unmarshal(b, dst); err != nil {
			//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
			return fmt.Errorf("Dispatch %s: invalid JSON", path)
		}
		return nil
	})
}

// dispatchAnswer sends GET <route>?<query> and hands the body of a 200 answer to read, which
// reads as much of it as it needs. Its errors name the read name.
func (c *apiClient) dispatchAnswer(ctx context.Context, route, name string, query url.Values, read func(io.Reader) error) error {
	if c.dispatch == "" {
		return fmt.Errorf("DISPATCH_URL is unset for %s", name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.dispatch+route+"?"+query.Encode(), nil)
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
		return &dispatchStatusError{name: name, status: resp.StatusCode}
	}
	return read(resp.Body)
}

// dispatchStatusError is a Dispatch answer other than 200, so a caller can tell a route the server
// lacks (404) from another failure.
type dispatchStatusError struct {
	name   string
	status int
}

func (e *dispatchStatusError) Error() string {
	return fmt.Sprintf("Dispatch %s: HTTP %d", e.name, e.status)
}
