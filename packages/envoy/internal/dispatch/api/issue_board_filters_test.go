package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

func TestIssueListQAcceptsBoardFilters(t *testing.T) {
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

func TestIssueListQEscapesWildcards(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "BOARD")
	other := createProjectIssue(t, handler, "BOARD", "Plan 20x updates", "")
	root := createProjectIssue(t, handler, "BOARD", "Plan 20% updates", "")
	child := createAtCutIssue(t, handler, "BOARD", "Plan 20% child", map[string]any{"parent": root})
	underscore := createProjectIssue(t, handler, "BOARD", "Retain the under_score", "")
	createProjectIssue(t, handler, "BOARD", "Do not match underXscore", "")

	for _, test := range []struct {
		name, path, params string
		keys               []string
		total              int
	}{
		{"literal wildcard and case", "/api/v2/issues", "project=BOARD&q=" + url.QueryEscape("PLAN 20%"), []string{root, child}, 2},
		{"literal underscore", "/api/v2/issues", "project=BOARD&q=under_score", []string{underscore}, 1},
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

func TestIssueListQMatchesKeyOrTitle(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "BOARD")
	want := createProjectIssue(t, handler, "BOARD", "ΟΣ", "")
	createProjectIssue(t, handler, "BOARD", "Ο", "")
	for _, query := range []string{"ος", "ΟΣ", want} {
		response := dispatchRequest(t, handler, http.MethodGet,
			"/api/v2/issues?project=BOARD&q="+url.QueryEscape(query), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("query %q: %d %s", query, response.Code, response.Body.String())
		}
		answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
		if answer.Total != 1 || len(answer.Items) != 1 || answer.Items[0].Key != want {
			t.Errorf("query %q: got %+v; want only %s", query, answer, want)
		}
	}
}

func TestIssueListUnreadComparesTheCallersReadMark(t *testing.T) {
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

func TestIssueListClaimTakeableIncludesUnclaimedDone(t *testing.T) {
	t.Parallel()
	handler, _ := routeStatusServer(t, &fakeRoster{})
	createTestProject(t, handler, "BOARD")
	done := createProjectIssue(t, handler, "BOARD", "Done without a claim", "")
	closeIssue(t, handler, done)
	response := dispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues?project=BOARD&status=done&claim=takeable&limit=1", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list unclaimed Done: %d %s", response.Code, response.Body.String())
	}
	answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
	if answer.Total != 1 || len(answer.Items) != 1 || answer.Items[0].Key != done {
		t.Errorf("got %+v; want only the unclaimed Done issue %s", answer, done)
	}
}

func TestIssueListClaimTakeablePagesAfterFiltering(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("active-session")
	handler, database := routeStatusServer(t, roster)
	createTestProject(t, handler, "BOARD")
	active := createProjectIssue(t, handler, "BOARD", "An active claim", "")
	gone := createProjectIssue(t, handler, "BOARD", "An ended claim", "")
	free := createProjectIssue(t, handler, "BOARD", "No claim yet", "")
	closed := createProjectIssue(t, handler, "BOARD", "Done without a claim", "")
	closeIssue(t, handler, closed)
	person := createProjectIssue(t, handler, "BOARD", "A person holds this claim", "")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+person+"/claim", map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("person claim: %d %s", response.Code, response.Body.String())
	}
	for _, test := range []struct{ issue, session string }{{active, "active-session"}, {gone, "ended-session"}} {
		response := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+test.issue+"/claim",
			map[string]any{"actor": claimActorBody(test.session, "Implementer")})
		if response.Code != http.StatusOK {
			t.Fatalf("claim %s: %d %s", test.issue, response.Code, response.Body.String())
		}
	}
	// The normal read must encounter this row and fail to decode it. The filtered
	// query must never build a summary for a row the active claim rules out.
	if _, err := database.Pool.Exec(t.Context(), `update issues set created_by = '[]'::jsonb where key = $1`, active); err != nil {
		t.Fatal(err)
	}
	control := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?ref="+active, nil, "alice")
	if control.Code != http.StatusInternalServerError {
		t.Fatalf("unfiltered unreadable summary control: %d %s; want 500", control.Code, control.Body.String())
	}
	const path = "/api/v2/issues?project=BOARD&sort=rank&limit=1&claim=takeable"
	var keys []string
	for _, offset := range []string{"&offset=0", "&offset=1", "&offset=2"} {
		response := dispatchRequest(t, handler, http.MethodGet, path+offset, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list takeable claims: %d %s", response.Code, response.Body.String())
		}
		answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
		if answer.Total != 3 || len(answer.Items) != 1 {
			t.Fatalf("page %s returned %d items, total %d; want one item, total three", offset, len(answer.Items), answer.Total)
		}
		keys = append(keys, answer.Items[0].Key)
	}
	want := []string{gone, free, closed}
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
	unclaimed := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/BOARD/issues?limit=1&claim=unclaimed&sort=rank", nil, "alice")
	if unclaimed.Code != http.StatusOK {
		t.Fatalf("list unclaimed issues while the roster refills: %d %s", unclaimed.Code, unclaimed.Body.String())
	}
	answer := decodeBody[page[displaymodel.IssueSummary]](t, unclaimed)
	if answer.Total != 2 || len(answer.Items) != 1 || (answer.Items[0].Key != free && answer.Items[0].Key != closed) {
		t.Errorf("fallback page: got %+v; want a page of %s and %s with their total", answer, free, closed)
	}
}

func TestIssueListOpenAsksKeepsIssuesWithAnOpenAsk(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	asked := tour.issue(t)
	project := tour.projectOf(t, asked)
	tour.ask(t, asked)
	createProjectIssue(t, tour.handler, project, "An issue without an ask", "")
	response := dispatchRequest(t, tour.handler, http.MethodGet,
		"/api/v2/projects/"+project+"/issues?open_asks=true", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list open asks: %d %s", response.Code, response.Body.String())
	}
	answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
	if answer.Total != 1 || len(answer.Items) != 1 || answer.Items[0].Key != asked.Key {
		t.Errorf("got %+v; want only %s", answer, asked.Key)
	}
}

func TestIssueListClaimTakeableFollowsTheTakeRule(t *testing.T) {
	t.Parallel()
	now := time.Unix(100000, 0)
	grace := contracts.IssueClaimUnresponsiveGrace
	roster := buildRouteRoster([]envoy.Session{
		{SessionID: "active", State: envoy.StateLive},
		{SessionID: "at-grace", State: envoy.StateUnresponsive, LastSeen: now.Add(-grace).UnixMilli()},
		{SessionID: "past-grace", State: envoy.StateUnresponsive, LastSeen: now.Add(-grace - time.Second).UnixMilli()},
	})
	encoded, err := roster.takeableClaimFilter(now)
	if err != nil {
		t.Fatal(err)
	}
	// The SQL tests a holder with `?`, which finds a key of a JSON object by binary search but
	// reads a JSON array from its start, once for each claimed issue: with arrays, claim=takeable
	// took 657 to 977 ms at 1,154 sessions (legion#12684, comment 8164798981). So each list must
	// decode as an object keyed by session ID.
	var filter struct {
		Listed           map[string]bool `json:"listed"`
		Blocked          map[string]bool `json:"blocked"`
		UnlistedTakeable bool            `json:"unlisted_takeable"`
	}
	if err := json.Unmarshal(encoded, &filter); err != nil {
		t.Fatalf("the filter %s does not key its lists by session ID: %v", encoded, err)
	}
	blocked, listed := slices.Sorted(maps.Keys(filter.Blocked)), slices.Sorted(maps.Keys(filter.Listed))
	if want := []string{"active", "at-grace"}; !slices.Equal(blocked, want) {
		t.Errorf("sessions whose claims cannot be taken = %v; want %v", blocked, want)
	}
	if want := []string{"active", "at-grace", "past-grace"}; !slices.Equal(listed, want) || !filter.UnlistedTakeable {
		t.Errorf("listed %v, unlisted takeable %t; want %v and a holder the full list does not name taken as gone", listed, filter.UnlistedTakeable, want)
	}
	roster.marks = envoy.MarksPartial
	if encoded, err = roster.takeableClaimFilter(now); err != nil || json.Unmarshal(encoded, &filter) != nil || filter.UnlistedTakeable {
		t.Errorf("a list that may leave out a standing mark: %s, %v; want an unlisted holder's claim kept", encoded, err)
	}
}
