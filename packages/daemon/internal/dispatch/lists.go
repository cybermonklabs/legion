package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire"
)

const (
	listPageLimit  = 200
	issuePageLimit = 250
	listWalks      = 5
)

// PositionInvalid is the code of a read that names a place after the end of an event log.
const PositionInvalid = "POSITION_INVALID"

const pageTokenExpired = "PAGE_TOKEN_EXPIRED"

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

type issuePullRequestPage struct {
	dispatchwire.Page[IssuePullRequest]
	Revision string `json:"revision"`
}

func (c *HTTPClient) issuePullRequestPages(ctx context.Context, path string) (pulls []IssuePullRequest, whole bool, err error) {
	var revision string
	for {
		var page issuePullRequestPage
		if err := c.request(ctx, http.MethodGet, fmt.Sprintf("%s?limit=%d&offset=%d", path, listPageLimit, len(pulls)), nil, &page); err != nil {
			return nil, false, err
		}
		if page.Items == nil {
			return nil, false, noItems(path)
		}
		if len(pulls) > 0 && page.Revision != revision {
			return nil, false, nil
		}
		revision = page.Revision
		pulls = append(pulls, page.Items...)
		if len(pulls) >= page.Total {
			return pulls, true, nil
		}
		if len(page.Items) == 0 {
			return nil, false, nil
		}
	}
}

func (c *HTTPClient) wholeIssueList(ctx context.Context, query url.Values) (issues []issueSummaryResponse, err error) {
	query.Set("continuation", "true")
	query.Set("limit", strconv.Itoa(issuePageLimit))
	for range listWalks {
		if issues, err = c.followIssueList(ctx, "/api/v2/issues?"+query.Encode()); !refusedAs(err, pageTokenExpired) {
			return issues, err
		}
	}
	return nil, err
}

func (c *HTTPClient) followIssueList(ctx context.Context, path string) ([]issueSummaryResponse, error) {
	var issues []issueSummaryResponse
	for {
		var page dispatchwire.Page[issueSummaryResponse]
		header, err := c.exchange(ctx, c.httpClient, http.MethodGet, path, "", nil, &page)
		if err != nil {
			return nil, err
		}
		if page.Items == nil {
			return nil, noItems(path)
		}
		issues = append(issues, page.Items...)
		next, more := nextPage(header, "/api/v2/issues")
		switch {
		case !more && len(issues) == page.Total:
			return issues, nil
		case !more || len(page.Items) == 0 || len(issues) >= page.Total:
			return nil, failedRead(path, "the pages do not make the whole list",
				fmt.Errorf("Dispatch's pages up to GET %s hold %d issues of a list of %d, and that page names a next one: %t",
					path, len(issues), page.Total, more))
		}
		path = next
	}
}

func followList[T any](ctx context.Context, c *HTTPClient, route string, query url.Values) ([]T, error) {
	var rows []T
	for path := route + "?" + query.Encode(); ; {
		var page dispatchwire.List[T]
		if err := c.request(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		if page.Items == nil {
			return nil, noItems(path)
		}
		rows = append(rows, page.Items...)
		if page.Next == nil {
			return rows, nil
		}
		if len(page.Items) == 0 || !strings.HasPrefix(*page.Next, route+"?") {
			return nil, failedRead(path, "the answer names a next page that does not follow it",
				fmt.Errorf("Dispatch's answer of GET %s holds %d items and names the next page %q", path, len(page.Items), *page.Next))
		}
		path = *page.Next
	}
}

func nextPage(header http.Header, route string) (string, bool) {
	for _, value := range header.Values("Link") {
		for link := range strings.SplitSeq(value, ",") {
			target, next := strings.CutSuffix(strings.TrimSpace(link), `>; rel="next"`)
			if next && strings.HasPrefix(target, "<"+route+"?") {
				return target[1:], true
			}
		}
	}
	return "", false
}

func readEvents[T any](ctx context.Context, c *HTTPClient, client *http.Client, path string) ([]T, error) {
	var page struct {
		Items []T `json:"items"`
	}
	if _, err := c.exchange(ctx, client, http.MethodGet, path, "", nil, &page); err != nil {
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
