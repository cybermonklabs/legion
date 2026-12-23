package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestBoardIssueListAcceptsBoardFilters(t *testing.T) {
	t.Parallel()
	for _, pattern := range []string{"/api/v2/issues", "/api/v2/projects/{key}/issues"} {
		t.Run(pattern, func(t *testing.T) {
			for _, route := range (&server{}).routes() {
				if route.Method != http.MethodGet || route.Pattern != pattern {
					continue
				}
				request := httptest.NewRequest(http.MethodGet, "/api/v2/issues?q=queue&open_asks=true&unread=true&claim=takeable&roots=true&limit=50", nil)
				if _, err := decodeV2Request(request, route); err != nil {
					t.Fatalf("decode Board's filtered page: %v", err)
				}
				return
			}
			t.Fatal("issue listing route not registered")
		})
	}
}

func TestBoardIssueListFiltersBeforePaging(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "BOARD")
	other := createProjectIssue(t, handler, "BOARD", "Plan 20x updates", "")
	root := createProjectIssue(t, handler, "BOARD", "Plan 20% updates", "")
	child := createAtCutIssue(t, handler, "BOARD", "Plan 20% child", map[string]any{"parent": root})

	for _, test := range []struct {
		name, path, params string
		keys               []string
		total              int
	}{
		{"literal wildcard and case", "/api/v2/issues", "project=BOARD&q=" + url.QueryEscape("PLAN 20%"), []string{root, child}, 2},
		{"roots only and filtered total", "/api/v2/projects/BOARD/issues", "roots=true&q=" + url.QueryEscape("20%") + "&limit=1", []string{root}, 1},
		{"key substring under rank sort", "/api/v2/issues", "project=BOARD&sort=-rank&q=" + url.QueryEscape(other), []string{other}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodGet, test.path+"?"+test.params, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("filtered listing: %d %s", response.Code, response.Body.String())
			}
			answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
			keys := make([]string, 0, len(answer.Items))
			for _, item := range answer.Items {
				keys = append(keys, item.Key)
			}
			slices.Sort(keys)
			slices.Sort(test.keys)
			if answer.Total != test.total || !slices.Equal(keys, test.keys) {
				t.Errorf("got keys %v, total %d; want keys %v, total %d", keys, answer.Total, test.keys, test.total)
			}
		})
	}
}

func TestBoardIssueListMatchesOpenAsksAndTheCallersReadMark(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	asked := tour.issue(t)
	project := tour.projectOf(t, asked)
	tour.ask(t, asked)
	createProjectIssue(t, tour.handler, project, "An issue without an ask", "")
	if mark := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/me/issues/"+asked.Key+"/state",
		map[string]int{"last_read_seq": 2147483647}, "alice"); mark.Code != http.StatusOK {
		t.Fatalf("mark issue read: %d %s", mark.Code, mark.Body.String())
	}
	path := "/api/v2/projects/" + project + "/issues?open_asks=true"
	for _, test := range []struct {
		login  string
		suffix string
		total  int
	}{{"alice", "", 1}, {"alice", "&unread=true", 0}, {"bob", "&unread=true", 1}} {
		response := dispatchRequest(t, tour.handler, http.MethodGet, path+test.suffix, nil, test.login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", path+test.suffix, test.login, response.Code, response.Body.String())
		}
		answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
		if answer.Total != test.total || len(answer.Items) != test.total {
			t.Errorf("%s as %s: got %d rows, total %d; want %d", path+test.suffix, test.login, len(answer.Items), answer.Total, test.total)
		}
		if test.total == 1 && len(answer.Items) == 1 && answer.Items[0].Key != asked.Key {
			t.Errorf("%s as %s: got %s, want %s", path+test.suffix, test.login, answer.Items[0].Key, asked.Key)
		}
	}
}

func TestBoardIssueListPagesAfterFilteringClaims(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("active-session")
	handler, _ := routeStatusServer(t, roster)
	createTestProject(t, handler, "BOARD")
	active := createProjectIssue(t, handler, "BOARD", "An active claim", "")
	gone := createProjectIssue(t, handler, "BOARD", "An ended claim", "")
	free := createProjectIssue(t, handler, "BOARD", "No claim yet", "")
	for _, test := range []struct{ issue, session string }{{active, "active-session"}, {gone, "ended-session"}} {
		response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+test.issue+"/claim",
			map[string]any{"actor": claimActorBody(test.session, "Implementer")})
		if response.Code != http.StatusOK {
			t.Fatalf("claim %s: %d %s", test.issue, response.Code, response.Body.String())
		}
	}
	const path = "/api/v2/issues?project=BOARD&sort=rank&limit=1&claim=takeable"
	var keys []string
	for _, offset := range []string{"&offset=0", "&offset=1"} {
		response := dispatchRequest(t, handler, http.MethodGet, path+offset, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list takeable claims: %d %s", response.Code, response.Body.String())
		}
		answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
		if answer.Total != 2 || len(answer.Items) != 1 {
			t.Fatalf("page %s returned %d items, total %d; want one item, total two", offset, len(answer.Items), answer.Total)
		}
		keys = append(keys, answer.Items[0].Key)
	}
	want := []string{gone, free}
	slices.Sort(want)
	slices.Sort(keys)
	if !slices.Equal(keys, want) {
		t.Errorf("takeable keys %v; want %v", keys, want)
	}

	roster.refilling.Store(true)
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "ENVOY_REFILLING" || response.Header().Get("Retry-After") != "7" {
		t.Errorf("list claims while the roster refills: %d %s; want 503 ENVOY_REFILLING with a 7s retry", response.Code, response.Body.String())
	}
}
