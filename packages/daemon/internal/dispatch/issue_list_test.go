package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
)

type issuePage struct {
	keys  []string
	total int
	links []string
}

func listedKeys(t *testing.T, serve func(query string) (issuePage, bool)) ([]string, []string, error) {
	t.Helper()
	var read []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues" {
			t.Errorf("request = %s %s, want GET /api/v2/issues", r.Method, r.URL.Path)
		}
		read = append(read, r.URL.RawQuery)
		page, ok := serve(r.URL.RawQuery)
		if !ok {
			w.WriteHeader(http.StatusGone)
			writeJSON(t, w, map[string]any{"error": "read the list again", "code": "PAGE_TOKEN_EXPIRED", "status": http.StatusGone})
			return
		}
		for _, link := range page.links {
			w.Header().Add("Link", link)
		}
		items := make([]map[string]any, len(page.keys))
		for i, key := range page.keys {
			items[i] = map[string]any{"key": key, "title": key, "status": "todo", "rank": "a"}
		}
		writeJSON(t, w, map[string]any{"items": items, "total": page.total, "limit": 250, "offset": 0})
	}))
	defer server.Close()
	issues, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ListIssues(context.Background(), "ACME", nil)
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	return keys, read, err
}

const firstIssuePage = "continuation=true&limit=250&project=ACME"

func nextIssuePage(token string) string {
	return fmt.Sprintf(`</api/v2/issues?limit=250&project=ACME&page_token=%s>; rel="next"`, token)
}

func TestAnIssueListFollowsTheNextPageThatEachAnswerNames(t *testing.T) {
	service := `</api/v2/openapi>; rel="service-desc", </api/v2/projects?offset=1>; rel="next"`
	keys, read, err := listedKeys(t, func(query string) (issuePage, bool) {
		return map[string]issuePage{
			firstIssuePage:                          {[]string{"ACME-1", "ACME-2"}, 4, []string{service, nextIssuePage("one")}},
			"limit=250&project=ACME&page_token=one": {[]string{"ACME-3"}, 4, []string{nextIssuePage("two") + ", " + service}},
			"limit=250&project=ACME&page_token=two": {[]string{"ACME-4"}, 4, []string{service}},
		}[query], true
	})
	if want := []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4"}; err != nil || !slices.Equal(keys, want) {
		t.Errorf("the list = %v, %v; want %v", keys, err, want)
	}
	if len(read) != 3 {
		t.Errorf("the client read %q; want each page once", read)
	}
}

func TestAnIssueListStartsAgainWhenItsPageTokenExpired(t *testing.T) {
	expired := 1
	keys, read, err := listedKeys(t, func(query string) (issuePage, bool) {
		if query == firstIssuePage {
			return issuePage{[]string{"ACME-1"}, 2, []string{nextIssuePage("one")}}, true
		}
		expired--
		return issuePage{[]string{"ACME-2"}, 2, nil}, expired < 0
	})
	if want := []string{"ACME-1", "ACME-2"}; err != nil || !slices.Equal(keys, want) || len(read) != 4 {
		t.Errorf("the list = %v, %v after %q; want %v after the first page two times", keys, err, read, want)
	}

	if keys, read, err = listedKeys(t, func(query string) (issuePage, bool) {
		return issuePage{[]string{"ACME-1"}, 2, []string{nextIssuePage("one")}}, query == firstIssuePage
	}); !refusedAs(err, "PAGE_TOKEN_EXPIRED") || len(read) != 2*listWalks {
		t.Errorf("a list whose token expires each time = %v, %v after %d reads; want the refusal after %d", keys, err, len(read), 2*listWalks)
	}
}

func TestAnIssueListWhosePagesDoNotMakeTheWholeListIsAnError(t *testing.T) {
	const later = "limit=250&project=ACME&page_token=one"
	again := []string{nextIssuePage("one")}
	for name, pages := range map[string]map[string]issuePage{
		"the first page names no next one": {firstIssuePage: {[]string{"ACME-1"}, 3, nil}},
		"a later page names no next one":   {firstIssuePage: {[]string{"ACME-1"}, 3, again}, later: {[]string{"ACME-2"}, 3, nil}},
		"a page names itself":              {firstIssuePage: {[]string{"ACME-1"}, 4, again}, later: {[]string{"ACME-2"}, 4, again}},
		"an empty page names itself":       {firstIssuePage: {[]string{"ACME-1"}, 3, again}, later: {nil, 3, again}},
		"the pages hold too many issues":   {firstIssuePage: {[]string{"ACME-1", "ACME-2"}, 1, nil}},
	} {
		t.Run(name, func(t *testing.T) {
			keys, _, err := listedKeys(t, func(query string) (issuePage, bool) { return pages[query], true })
			if err == nil || !strings.Contains(err.Error(), "of a list of") {
				t.Errorf("the list = %v, %v; want an error that names both numbers of issues", keys, err)
			}
		})
	}
}
