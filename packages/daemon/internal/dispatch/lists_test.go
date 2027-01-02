package dispatch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestAWholeListThatMovesBetweenItsPagesMissesNoRow(t *testing.T) {
	const listed = 450
	rows := make([]string, listed)
	for i := range rows {
		rows[i] = "row-" + strconv.Itoa(i)
	}
	for _, tc := range []struct {
		name     string
		move     func(request int, rows []string) []string
		requests int
		fails    bool
	}{
		{name: "a list that stands still", move: func(_ int, rows []string) []string { return rows }, requests: 3},
		{name: "a row removed from a page already read", requests: 5, move: func(request int, rows []string) []string {
			if request == 2 {
				return slices.Delete(rows, 10, 11)
			}
			return rows
		}},
		{name: "a row removed from a page still to read", requests: 3, move: func(request int, rows []string) []string {
			if request == 2 {
				return slices.Delete(rows, 300, 301)
			}
			return rows
		}},
		{name: "a row added before the page being read", requests: 5, move: func(request int, rows []string) []string {
			if request == 2 {
				return slices.Insert(rows, 0, "new")
			}
			return rows
		}},
		{name: "a row added at the end", requests: 3, move: func(request int, rows []string) []string {
			if request == 3 {
				return append(rows, "new")
			}
			return rows
		}},
		{name: "a list that shrinks to the page already read", requests: 3, move: func(request int, rows []string) []string {
			if request == 2 {
				return rows[:150]
			}
			return rows
		}},
		{name: "a list that moves before every page", requests: 2 * listWalks, fails: true, move: func(request int, rows []string) []string {
			return slices.Insert(rows, 0, "new-"+strconv.Itoa(request))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held, requests := slices.Clone(rows), 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				held = tc.move(requests, held)
				writeJSON(t, w, dispatchtest.Page(r.URL.Query(), held))
			}))
			defer server.Close()
			read, err := wholeList(context.Background(), New(server.URL, dispatchtest.Contract, nil), "/api/v2/rows", func(row string) string { return row })
			if requests != tc.requests {
				t.Errorf("the client sent %d requests, want %d", requests, tc.requests)
			}
			var failure *readFailure
			switch {
			case tc.fails:
				if !errors.As(err, &failure) || !strings.Contains(err.Error(), "/api/v2/rows") || read != nil {
					t.Errorf("the list is %d rows, %v; want a failed read that names the list", len(read), err)
				}
			case err != nil || !slices.Equal(read, held):
				t.Errorf("the list is %d rows, %v; want the %d rows Dispatch holds", len(read), err, len(held))
			}
		})
	}
}

func TestAListIsFollowedToItsLastPage(t *testing.T) {
	t.Parallel()
	rows := make([]string, 450)
	for i := range rows {
		rows[i] = "row-" + strconv.Itoa(i)
	}
	for _, tc := range []struct {
		name     string
		next     func(from *string) *string
		requests int
		fails    bool
	}{
		{name: "pages that each name the next", next: func(from *string) *string { return from }, requests: 3},
		{name: "a next page of another list", next: func(*string) *string { return new("/api/v2/other?page_token=1") }, requests: 1, fails: true},
		{name: "a next page at another server", next: func(*string) *string { return new("@other.example/api/v2/rows?page_token=1") }, requests: 1, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if kept := r.URL.Query().Get("issue"); kept != "LEGION-5" {
					t.Errorf("request %d asks for the rows of %q, want LEGION-5's", requests, kept)
				}
				page := dispatchtest.List(r.URL, rows)
				page.Next = tc.next(page.Next)
				writeJSON(t, w, page)
			}))
			defer server.Close()
			read, err := followList[string](t.Context(), New(server.URL, dispatchtest.Contract, nil), "/api/v2/rows", url.Values{"issue": {"LEGION-5"}, "limit": {"200"}})
			if requests != tc.requests {
				t.Errorf("the client sent %d requests, want %d", requests, tc.requests)
			}
			if tc.fails != (err != nil) || !tc.fails && !slices.Equal(read, rows) {
				t.Errorf("the list is %d rows, %v; want each of the %d rows: %t", len(read), err, len(rows), !tc.fails)
			}
		})
	}
}

// TestIssuePullRequestsReadsOneRevisionOfTheList reads an issue's pull requests from pages that each
// name the revision of the whole list they were cut from. A page of another revision than the first
// page's makes the client read the list again, so it never joins a pull request's old state on one
// page to a newer list on the next.
func TestIssuePullRequestsReadsOneRevisionOfTheList(t *testing.T) {
	closed := []IssuePullRequest{{Repo: "acme/widgets", Number: 1, State: "closed"}, {Repo: "acme/widgets", Number: 2, State: "closed"},
		{Repo: "acme/widgets", Number: 3, State: "closed"}}
	reopened := slices.Clone(closed)
	reopened[0].State = "open"
	for _, tc := range []struct {
		name     string
		list     func(request int) ([]IssuePullRequest, string)
		requests int
		want     []IssuePullRequest
	}{
		{name: "a list that stands still", requests: 2, want: closed, list: func(int) ([]IssuePullRequest, string) { return closed, "1" }},
		{name: "a pull request on the first page reopened before the second page", requests: 4, want: reopened,
			list: func(request int) ([]IssuePullRequest, string) {
				if request == 1 {
					return closed, "1"
				}
				return reopened, "2"
			}},
		{name: "a list whose revision moves before every page", requests: 2 * listWalks,
			list: func(request int) ([]IssuePullRequest, string) { return closed, strconv.Itoa(request) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				rows, revision := tc.list(requests)
				offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
				from := min(offset, len(rows))
				writeJSON(t, w, map[string]any{"items": rows[from:min(from+2, len(rows))], "total": len(rows), "limit": 2, "offset": offset,
					"revision": revision})
			}))
			defer server.Close()
			read, err := New(server.URL, dispatchtest.Contract, nil).IssuePullRequests(context.Background(), "ACME-1")
			if requests != tc.requests {
				t.Errorf("the client sent %d requests, want %d", requests, tc.requests)
			}
			var failure *readFailure
			switch {
			case tc.want == nil:
				if !errors.As(err, &failure) || read != nil {
					t.Errorf("the list is %+v, %v; want a failed read", read, err)
				}
			case err != nil || !slices.Equal(read, tc.want):
				t.Errorf("the list is %+v, %v; want %+v, one revision of it", read, err, tc.want)
			}
		})
	}
}
