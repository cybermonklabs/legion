package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
)

const (
	listPageLimit = 200
	listWalks     = 5
)

// PositionInvalid is the code of a read that names a place after the end of an event log.
const PositionInvalid = "POSITION_INVALID"

func wholeList[T any](ctx context.Context, c *HTTPClient, path string, id func(T) string) ([]T, error) {
	for range listWalks {
		rows, joined, err := walkList(ctx, c, path, id)
		if err != nil || joined {
			return rows, err
		}
	}
	return nil, failedRead(path, "the list changed while its pages were read",
		fmt.Errorf("read the Dispatch list %s: it changed between two of its pages in each of %d reads", path, listWalks))
}

func walkList[T any](ctx context.Context, c *HTTPClient, path string, id func(T) string) (rows []T, joined bool, err error) {
	for {
		offset := max(len(rows)-1, 0)
		var page dispatchwire.Page[T]
		if err := c.request(ctx, http.MethodGet, fmt.Sprintf("%s?limit=%d&offset=%d", path, listPageLimit, offset), nil, &page); err != nil {
			return nil, false, err
		}
		if page.Items == nil {
			return nil, false, noItems(path)
		}
		added := page.Items
		if len(rows) > 0 {
			if len(added) == 0 || id(added[0]) != id(rows[len(rows)-1]) {
				return nil, false, nil
			}
			added = added[1:]
		}
		rows = append(rows, added...)
		if offset+len(page.Items) >= page.Total {
			return rows, true, nil
		}
		if len(added) == 0 {
			return nil, false, nil
		}
	}
}

func readEvents[T any](ctx context.Context, c *HTTPClient, client *http.Client, path string) ([]T, error) {
	var page struct {
		Items []T `json:"items"`
	}
	if err := c.requestThrough(ctx, client, http.MethodGet, path, "", nil, &page); err != nil {
		return nil, err
	}
	if page.Items == nil {
		return nil, noItems(path)
	}
	return page.Items, nil
}

func issueEvents[T any](ctx context.Context, c *HTTPClient, client *http.Client, key string, query url.Values) ([]T, error) {
	events, err := readEvents[T](ctx, c, client, "/api/v2/issues/"+url.PathEscape(key)+"/events?"+query.Encode())
	if refusedAs(err, PositionInvalid) {
		return nil, nil
	}
	return events, err
}

func refusedAs(err error, code string) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Code == code
}

func noItems(path string) error {
	return failedRead(path, "the response holds no items", fmt.Errorf("Dispatch's answer of GET %s holds no items", path))
}
