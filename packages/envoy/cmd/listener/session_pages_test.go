package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const noTotal = -1

type sessionPage struct {
	ids   []string
	total int
	next  string
}

func sessionListServer(t *testing.T, d *listenerDeps) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(v1Routes(t, d))
	t.Cleanup(server.Close)
	return server
}

func getSessions(t *testing.T, server *httptest.Server, target string) *http.Response {
	t.Helper()
	base, err := url.Parse(server.URL + "/v1/sessions")
	if err != nil {
		t.Fatal(err)
	}
	reference, err := url.Parse(target)
	if err != nil {
		t.Fatalf("the target %q does not parse: %v", target, err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base.ResolveReference(reference).String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return response
}

func sessionPageOf(t *testing.T, response *http.Response, target string) sessionPage {
	t.Helper()
	rows := readFilteredQuery[[]listenerwire.SessionInfo](t, response, target, http.StatusOK)
	if rows == nil {
		t.Fatalf("GET %s answered null, want an array", target)
	}
	page := sessionPage{ids: make([]string, 0, len(rows)), total: noTotal}
	for _, row := range rows {
		page.ids = append(page.ids, row.SessionID)
	}
	if total, ok := listenerwire.SessionsTotal(response.Header); ok {
		page.total = total
	}
	page.next, _ = listenerwire.SessionsNextPage(response.Header)
	return page
}

func readSessionPage(t *testing.T, server *httptest.Server, target string) sessionPage {
	t.Helper()
	return sessionPageOf(t, getSessions(t, server, target), target)
}

func readSessionPages(t *testing.T, server *httptest.Server, first string) []sessionPage {
	t.Helper()
	var pages []sessionPage
	for target := first; target != ""; target = pages[len(pages)-1].next {
		if len(pages) == 20 {
			t.Fatalf("GET %s led past 20 pages", first)
		}
		pages = append(pages, readSessionPage(t, server, target))
	}
	return pages
}

func pageIDs(pages []sessionPage) [][]string {
	ids := make([][]string, 0, len(pages))
	for _, page := range pages {
		ids = append(ids, page.ids)
	}
	return ids
}

func pageTotals(pages []sessionPage) []int {
	totals := make([]int, 0, len(pages))
	for _, page := range pages {
		totals = append(totals, page.total)
	}
	return totals
}

func awaitSessionCopy(t *testing.T, d *listenerDeps, want ...string) {
	t.Helper()
	testwait.Until(t, "the copy to list exactly "+strings.Join(want, ", "), func() (error, bool) {
		entries, err := d.sessions.List(sessionsListing...)
		if err != nil {
			return err, false
		}
		listed := make([]string, 0, len(entries))
		for _, entry := range entries {
			listed = append(listed, entry.SessionID)
		}
		return nil, slices.Equal(listed, want)
	})
}

func TestAPagedSessionListAnswersEachSessionOnceWhileSessionsRegisterAndLeave(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	replica := stalledSessionsReplica(t, d.client, now)
	for _, id := range []string{"s5", "s2", "s6", "s1", "s4", "s3"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	awaitSessionCopy(t, replica, "s1", "s2", "s3", "s4", "s5", "s6")
	servers := []*httptest.Server{sessionListServer(t, d), sessionListServer(t, replica)}

	first := readSessionPage(t, servers[0], "/v1/sessions?limit=2")
	register(t, d, "s1a", session.SessionEntry{MachineID: "test-machine", Title: "worker s1a"})
	register(t, d, "s7", session.SessionEntry{MachineID: "test-machine", Title: "worker s7"})
	if err := d.sessions.Delete(testwait.Context(t), "s4"); err != nil {
		t.Fatalf("delete s4: %v", err)
	}
	awaitSessionCopy(t, replica, "s1", "s1a", "s2", "s3", "s5", "s6", "s7")
	second := readSessionPage(t, servers[1], first.next)
	if err := d.sessions.Delete(testwait.Context(t), "s3"); err != nil {
		t.Fatalf("delete s3: %v", err)
	}
	awaitSessionCopy(t, d, "s1", "s1a", "s2", "s5", "s6", "s7")
	third := readSessionPage(t, servers[0], second.next)

	pages := []sessionPage{first, second, third}
	want := [][]string{{"s1", "s2"}, {"s3", "s5"}, {"s6", "s7"}}
	if got := pageIDs(pages); !slices.EqualFunc(got, want, slices.Equal) || first.next == "" || second.next == "" || third.next != "" {
		t.Fatalf("the pages of limit 2, read across two replicas while s1a and s7 registered and s4 and s3 left, are %v with next links %q, %q, %q;"+
			" want %v, with a next link on all but the last page", got, first.next, second.next, third.next, want)
	}
	if totals := pageTotals(pages); !slices.Equal(totals, []int{6, 6, 6}) {
		t.Errorf("the pages carry the totals %v, want 6 on each, the six sessions of the first page's snapshot", totals)
	}

	t.Run("laggingReplicaProbe", probeLaggingSessionReplica)
}

func probeLaggingSessionReplica(t *testing.T) {
	d, _ := stalledSessionsRig(t)
	proxy := testnats.StartProxy(t, d.client.Conn.ConnectedUrl())
	replica, _ := stalledSessionsRigOn(t, proxy.URL())
	for _, id := range []string{"a", "c", "d"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	awaitSessionCopy(t, replica, "a", "c", "d")
	warm, lagging := sessionListServer(t, d), sessionListServer(t, replica)
	proxy.FreezeServerReplies()
	defer proxy.Restore()
	replica.sessions.Disconnected()
	register(t, d, "b", session.SessionEntry{MachineID: "test-machine", Title: "worker b"})

	const list = "/v1/sessions"
	warmBefore, laggingBefore := readSessionPage(t, warm, list), readSessionPage(t, lagging, list)
	if !slices.Equal(warmBefore.ids, []string{"a", "b", "c", "d"}) || !slices.Equal(laggingBefore.ids, []string{"a", "c", "d"}) {
		t.Fatalf("control must serve different ready copies before the walk: current=%v lagging=%v", warmBefore.ids, laggingBefore.ids)
	}
	first := readSessionPage(t, warm, list+"?limit=1")
	if !slices.Equal(first.ids, []string{"a"}) || first.total != 4 || first.next == "" {
		t.Fatalf("first page = %+v, want a, total 4 and a next link", first)
	}
	second := readSessionPage(t, lagging, first.next)
	if second.next == "" {
		t.Fatalf("second page = %+v, want a next link", second)
	}
	pages := append([]sessionPage{first, second}, readSessionPages(t, warm, second.next)...)
	warmAfter := readSessionPage(t, warm, list)
	if !slices.Equal(warmAfter.ids, warmBefore.ids) {
		t.Fatalf("control: stable session membership changed: before %v after %v", warmBefore.ids, warmAfter.ids)
	}
	want := [][]string{{"a"}, {"b"}, {"c"}, {"d"}}
	if got := pageIDs(pages); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("current, lagging, then current replicas list %v with totals %v, want %v for sessions registered throughout the walk", got, pageTotals(pages), want)
	}
}

func TestAFilteredSessionPageLeadsPastTheSessionsItsSelectorsLeaveOut(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, entry := range map[string]session.SessionEntry{
		"a1": {MachineID: "other-machine", Title: "worker"},
		"a2": {MachineID: "test-machine", Title: "build (@Scout subagent)"},
		"a3": {MachineID: "test-machine"},
		"a4": {MachineID: "test-machine", Title: "the caller"},
		"b1": {MachineID: "test-machine", Title: "reviewer"},
		"b2": {MachineID: "other-machine", Title: "reviewer"},
		"b3": {MachineID: "test-machine", Title: "notes (@Scout subagent) kept"},
		"c1": {MachineID: "test-machine", Title: "lead"},
	} {
		register(t, d, id, entry)
	}
	server := sessionListServer(t, d)

	unfiltered := readSessionPage(t, server, "/v1/sessions?limit=3")
	if !slices.Equal(unfiltered.ids, []string{"a1", "a2", "a3"}) || unfiltered.total != 8 || unfiltered.next == "" {
		t.Fatalf("the first unfiltered page of 3 holds %v with total %d and next link %q, want a1, a2 and a3, which the selectors below leave out, total 8 and a next link",
			unfiltered.ids, unfiltered.total, unfiltered.next)
	}
	const first = "/v1/sessions?limit=1&machine=test-machine&subagents=false&untitled=false&exclude_ids=a4"
	pages := readSessionPages(t, server, first)
	want := [][]string{{"b1"}, {"b3"}, {"c1"}}
	if got := pageIDs(pages); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("GET %s and its next links read %v, want %v", first, got, want)
	}
	if totals := pageTotals(pages); !slices.Equal(totals, []int{3, 3, 3}) {
		t.Errorf("GET %s and its next links carry the totals %v, want 3 on each", first, totals)
	}
}

func TestEachSessionSelectorLeavesOutOnlyTheSessionsItNames(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, entry := range map[string]session.SessionEntry{
		"host":          {MachineID: "listener-1", Host: "box-1", Title: "on box-1 by its host"},
		"machine":       {MachineID: "box-1", Title: "on box-1 by its machine"},
		"other":         {MachineID: "box-2", Title: "on box-2"},
		"subagent":      {MachineID: "box-2", Title: "build (@Scout subagent)"},
		"subagent-word": {MachineID: "box-2", Title: "notes (@Scout subagent) later"},
		"subagent-bare": {MachineID: "box-2", Title: "(subagent)"},
		"untitled":      {MachineID: "box-2"},
	} {
		register(t, d, id, entry)
	}
	all := []string{"host", "machine", "other", "subagent", "subagent-bare", "subagent-word", "untitled"}
	server := sessionListServer(t, d)
	for _, test := range []struct {
		query string
		want  []string
	}{
		{"", all},
		{"machine=box-1", []string{"host", "machine"}},
		{"machine=listener-1", []string{"host"}},
		{"machine=box", []string{}},
		{"subagents=true&untitled=true", all},
		{"subagents=false", []string{"host", "machine", "other", "subagent-bare", "subagent-word", "untitled"}},
		{"untitled=false", []string{"host", "machine", "other", "subagent", "subagent-bare", "subagent-word"}},
		{"exclude_ids=other,unknown,host", []string{"machine", "subagent", "subagent-bare", "subagent-word", "untitled"}},
		{"machine=box-2&subagents=false&untitled=false&exclude_ids=other", []string{"subagent-bare", "subagent-word"}},
		{"dir=x&machine=box-2", []string{}},
	} {
		target := "/v1/sessions?" + test.query
		if page := readSessionPage(t, server, target); !slices.Equal(page.ids, test.want) || page.next != "" || page.total != noTotal {
			t.Errorf("GET %s lists %v with next link %q and total %d, want %v with neither a next link nor a total", target, page.ids, page.next, page.total, test.want)
		}
	}
}

func TestASessionListWithoutALimitAnswersTheWholeArrayAlone(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s3", "s1", "s2"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id, Dir: "/test/work"})
	}
	server := sessionListServer(t, d)
	answer := func(target string) ([]byte, http.Header) {
		t.Helper()
		response := getSessions(t, server, target)
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read GET %s: %v", target, err)
		}
		if response.StatusCode != http.StatusOK || response.Header.Values("Link") != nil {
			t.Fatalf("GET %s: status %d, Link %q; want 200 and no Link", target, response.StatusCode, response.Header.Values("Link"))
		}
		return raw, response.Header
	}

	whole, header := answer("/v1/sessions")
	if values := header.Values(listenerwire.SessionsTotalHeader); values != nil {
		t.Errorf("GET /v1/sessions carries %s %q, want none", listenerwire.SessionsTotalHeader, values)
	}
	if page := readSessionPage(t, server, "/v1/sessions"); !slices.Equal(page.ids, []string{"s1", "s2", "s3"}) {
		t.Fatalf("GET /v1/sessions lists %v, want every session in the order of its id", page.ids)
	}
	if filtered, _ := answer("/v1/sessions?machine=test-machine"); !bytes.Equal(filtered, whole) {
		t.Errorf("GET /v1/sessions?machine=test-machine answered\n%s\nwant the bytes GET /v1/sessions answers:\n%s", filtered, whole)
	}
	for _, target := range []string{"/v1/sessions?limit=3", "/v1/sessions?limit=" + strconv.Itoa(listenerwire.MaxSessionPageLimit)} {
		page, header := answer(target)
		if !bytes.Equal(page, whole) {
			t.Errorf("GET %s answered\n%s\nwant the bytes GET /v1/sessions answers:\n%s", target, page, whole)
		}
		if total, ok := listenerwire.SessionsTotal(header); !ok || total != 3 {
			t.Errorf("GET %s carries %s %q, want 3", target, listenerwire.SessionsTotalHeader, header.Values(listenerwire.SessionsTotalHeader))
		}
	}
}

func TestAPageTokenCarriesOnlyTheReadItsSelectorsMade(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s1", "s2", "s3", "s4"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	server := sessionListServer(t, d)
	first := readSessionPage(t, server, "/v1/sessions?limit=1&machine=test-machine")
	next, err := url.Parse(first.next)
	if err != nil || first.next == "" {
		t.Fatalf("the first page's next link is %q (%v), want a target", first.next, err)
	}
	token := next.Query().Get(listenerwire.SessionsPageTokenKey)
	if token == "" {
		t.Fatalf("the next link %q carries no page_token", first.next)
	}
	escaped := url.QueryEscape(token)

	for _, test := range []struct {
		query string
		want  []string
		next  bool
	}{
		{"limit=2&machine=test-machine&page_token=" + escaped, []string{"s2", "s3"}, true},
		{"machine=test-machine&page_token=" + escaped, []string{"s2", "s3", "s4"}, false},
	} {
		target := "/v1/sessions?" + test.query
		if page := readSessionPage(t, server, target); !slices.Equal(page.ids, test.want) || (page.next != "") != test.next || page.total != 4 {
			t.Errorf("GET %s lists %v with total %d and next link %q, want %v, total 4 and a next link %v", target, page.ids, page.total, page.next, test.want, test.next)
		}
	}

	for _, refused := range []struct {
		query string
		code  string
		key   string
	}{
		{"limit=1&machine=other-machine&page_token=" + escaped, listenerwire.CodePageTokenFilters, listenerwire.SessionsPageTokenKey},
		{"limit=1&page_token=" + escaped, listenerwire.CodePageTokenFilters, listenerwire.SessionsPageTokenKey},
		{"limit=1&machine=test-machine&page_token=not-a-token%21", listenerwire.CodePageTokenInvalid, listenerwire.SessionsPageTokenKey},
		{"limit=0", "", listenerwire.SessionsLimitKey},
		{"limit=" + strconv.Itoa(listenerwire.MaxSessionPageLimit+1), "", listenerwire.SessionsLimitKey},
		{"subagents=maybe", "", listenerwire.SessionsSubagentsKey},
	} {
		target := "/v1/sessions?" + refused.query
		answer := readFilteredQuery[listenerwire.APIError](t, getSessions(t, server, target), target, http.StatusBadRequest)
		if answer.Code != refused.code || !slices.Equal(answer.Expected, []string{refused.key}) || answer.Error == "" {
			t.Errorf("GET %s = %+v, want code %q, expected [%s] and an error", target, answer, refused.code, refused.key)
		}
	}
}

func TestAnEdgeCallersPagesHoldOnlyTheSessionsItMaySee(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, project := range map[string]string{"a": "OUT", "b": "OTHER", "c": "OTHER", "d": "OUT"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id, Projects: []string{project}})
	}
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil)
	var pages []sessionPage
	for target := "/v1/sessions?limit=1"; target != ""; target = pages[len(pages)-1].next {
		if len(pages) == 4 {
			t.Fatalf("the edge caller's pages ran past 4: %v", pageIDs(pages))
		}
		pages = append(pages, sessionPageOf(t, filteredQueryAtEdge(t, handler, target, "a", "OUT").Result(), target))
	}
	if want := [][]string{{"a"}, {"d"}}; !slices.EqualFunc(pageIDs(pages), want, slices.Equal) || !slices.Equal(pageTotals(pages), []int{2, 2}) {
		t.Errorf("an edge caller of project OUT read the pages %v with totals %v, want %v with total 2 on each", pageIDs(pages), pageTotals(pages), want)
	}
}
