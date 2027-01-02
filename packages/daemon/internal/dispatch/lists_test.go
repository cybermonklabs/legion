package dispatch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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

// TestIssuePullRequestsTakesNoAnswerWithoutTheList keeps an answer that names no list apart from one
// that names an empty list, because the withdrawal of a defect goes through where nothing is open.
func TestIssuePullRequestsTakesNoAnswerWithoutTheList(t *testing.T) {
	for _, tc := range []struct {
		name, member string
		want         []IssuePullRequest
	}{
		{name: "no list", member: ``},
		{name: "null", member: `, "pull_requests": null`},
		{name: "an empty list", member: `, "pull_requests": []`, want: []IssuePullRequest{}},
		{name: "one open and one closed", want: []IssuePullRequest{{Repo: "acme/widgets", Number: 1, State: "open"}, {Repo: "acme/gears", Number: 2, State: "closed"}},
			member: `, "pull_requests": [{"repo": "acme/widgets", "number": 1, "state": "open"}, {"repo": "acme/gears", "number": 2, "state": "closed"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, r.Method+" "+r.URL.String())
				_, _ = w.Write([]byte(`{"key": "ACME-1"` + tc.member + `}`))
			}))
			defer server.Close()
			read, err := New(server.URL, dispatchtest.Contract, nil).IssuePullRequests(context.Background(), "ACME-1")
			if want := []string{"GET /api/v2/issues/ACME-1?exclude=artifacts&include=pull_requests"}; !slices.Equal(asked, want) {
				t.Errorf("the client asked %q, want %q", asked, want)
			}
			var failure *readFailure
			switch {
			case tc.want == nil:
				if !errors.As(err, &failure) || read != nil {
					t.Errorf("the list is %+v, %v; want a failed read", read, err)
				}
			case err != nil || read == nil || !slices.Equal(read, tc.want):
				t.Errorf("the list is %+v, %v; want %+v", read, err, tc.want)
			}
		})
	}
}
