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

func (c *apiClient) dispatchRead(ctx context.Context, path string, query url.Values, dst any) error {
	return c.dispatchReadAt(ctx, "/api/v2/"+path, path, query, dst)
}

// dispatchInternalRead reads one of the calls that Dispatch serves to its own programs alone, under
// /api/internal.
func (c *apiClient) dispatchInternalRead(ctx context.Context, path string, query url.Values, dst any) error {
	return c.dispatchReadAt(ctx, "/api/internal/"+path, path, query, dst)
}

func (c *apiClient) dispatchReadAt(ctx context.Context, route, path string, query url.Values, dst any) error {
	return c.dispatchAnswer(ctx, route, path, query, func(body io.Reader) error {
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

type dispatchStatusError struct {
	name   string
	status int
}

func (e *dispatchStatusError) Error() string {
	return fmt.Sprintf("Dispatch %s: HTTP %d", e.name, e.status)
}
