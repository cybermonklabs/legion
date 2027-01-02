package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
)

const dispatchPage = "200"

var mergeBotRecords = map[string]string{"staging": "stagings", "groups": "groups", "journal": "entries", "target-reports": "batches"}

func (c *apiClient) dispatchGet(ctx context.Context, path, repo, day string, dst any) error {
	raw, err := c.dispatchDayRaw(ctx, path, repo, day)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch merge-bot/%s: invalid JSON", path)
	}
	return nil
}

func (c *apiClient) dispatchRows(ctx context.Context, path string, query url.Values) ([]json.RawMessage, error) {
	query = maps.Clone(query)
	query.Set("limit", dispatchPage)
	rows := []json.RawMessage{}
	for {
		var page struct {
			Items []json.RawMessage `json:"items"`
			Total *int              `json:"total"`
			Next  *string           `json:"next"`
		}
		if err := c.dispatchInternalRead(ctx, path, query, &page); err != nil {
			return nil, err
		}
		if page.Items == nil || page.Total == nil {
			//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
			return nil, fmt.Errorf("Dispatch %s: the answer holds no items list", path)
		}
		rows = append(rows, page.Items...)
		if page.Next == nil {
			if len(rows) != *page.Total {
				//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
				return nil, fmt.Errorf("Dispatch %s: the pages hold %d of %d rows", path, len(rows), *page.Total)
			}
			return rows, nil
		}
		next, err := url.Parse(*page.Next)
		if err != nil || next.Path != "/api/internal/"+path || next.Query().Get("page_token") == query.Get("page_token") {
			//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
			return nil, fmt.Errorf("Dispatch %s: no page follows %q", path, *page.Next)
		}
		query = next.Query()
	}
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
