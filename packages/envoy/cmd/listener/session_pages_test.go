package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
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

func getSessionsRaw(t *testing.T, server *httptest.Server, rawQuery string) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/v1/sessions?"+rawQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("GET /v1/sessions?%s: %v", rawQuery, err)
	}
	return response
}

func sessionPageOf(t *testing.T, response *http.Response, target string) sessionPage {
	t.Helper()
	header := response.Header
	rows := readFilteredQuery[[]listenerwire.SessionInfo](t, response, target, http.StatusOK)
	if rows == nil {
		t.Fatalf("GET %s answered null, want an array", target)
	}
	page := sessionPage{ids: make([]string, 0, len(rows)), total: noTotal}
	for _, row := range rows {
		page.ids = append(page.ids, row.SessionID)
	}
	switch totals := header.Values("Envoy-Total"); len(totals) {
	case 0:
	case 1:
		total, err := strconv.Atoi(totals[0])
		if err != nil {
			t.Fatalf("GET %s carries Envoy-Total %q, want a whole number", target, totals[0])
		}
		page.total = total
	default:
		t.Fatalf("GET %s carries Envoy-Total %q, want one value", target, totals)
	}
	switch links := header.Values("Link"); len(links) {
	case 0:
	case 1:
		linked, opened := strings.CutPrefix(links[0], "<")
		linked, closed := strings.CutSuffix(linked, `>; rel="next"`)
		if !opened || !closed || !strings.HasPrefix(linked, "/v1/sessions?") {
			t.Fatalf(`GET %s carries Link %q, want one </v1/sessions?...>; rel="next"`, target, links[0])
		}
		page.next = linked
	default:
		t.Fatalf("GET %s carries Link %q, want one value", target, links)
	}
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

func pageTokenOf(t *testing.T, page sessionPage) string {
	t.Helper()
	next, err := url.Parse(page.next)
	if err != nil || page.next == "" {
		t.Fatalf("the page's next link is %q (%v), want a target", page.next, err)
	}
	token := next.Query().Get("page_token")
	if token == "" {
		t.Fatalf("the next link %q carries no page_token", page.next)
	}
	return token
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

func refusedSessionsQuery(t *testing.T, response *http.Response, target string, status int, code string, expected ...string) {
	t.Helper()
	answer := readFilteredQuery[listenerwire.APIError](t, response, target, status)
	if answer.Code != code || !slices.Equal(answer.Expected, expected) || answer.Error == "" {
		t.Errorf("GET %s = %+v, want code %q, expected %q and an error", target, answer, code, expected)
	}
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
}

func TestALaterPageWaitsUntilItsCopyHoldsEverySessionTheFirstPageCounted(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	proxy := testnats.StartProxy(t, d.client.Conn.ConnectedUrl())
	replica, _ := stalledSessionsRigOn(t, proxy.URL())
	replica.clock = nil
	for _, id := range []string{"a", "c", "d"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	awaitSessionCopy(t, replica, "a", "c", "d")
	current, lagging := sessionListServer(t, d), sessionListServer(t, replica)
	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	register(t, d, "b", session.SessionEntry{MachineID: "test-machine", Title: "worker b"})
	if ids := readSessionPage(t, lagging, "/v1/sessions").ids; !slices.Equal(ids, []string{"a", "c", "d"}) {
		t.Fatalf("the lagging listener lists %v, want a, c and d: its copy must serve without b", ids)
	}

	first := readSessionPage(t, current, "/v1/sessions?limit=1")
	if !slices.Equal(first.ids, []string{"a"}) || first.total != 4 || first.next == "" {
		t.Fatalf("the first page of 1 holds %v with total %d and next link %q, want a, total 4 and a next link", first.ids, first.total, first.next)
	}
	behind := getSessions(t, lagging, first.next)
	if retry := behind.Header.Get("Retry-After"); retry != "5" {
		t.Errorf("the lagging listener's answer to the second page carries Retry-After %q, want 5", retry)
	}
	refusedSessionsQuery(t, behind, first.next, http.StatusServiceUnavailable, "refilling")
	pages := append([]sessionPage{first}, readSessionPages(t, current, first.next)...)
	if want := [][]string{{"a"}, {"b"}, {"c"}, {"d"}}; !slices.EqualFunc(pageIDs(pages), want, slices.Equal) {
		t.Errorf("the current listener answers the pages %v, want %v", pageIDs(pages), want)
	}

	proxy.Restore()
	if _, err := replica.sessions.WaitCopyHorizon(testwait.Context(t), d.sessions.CopyHorizon()); err != nil {
		t.Fatalf("wait for the lagging copy to hold the current copy's horizon: %v", err)
	}
	if caught := readSessionPage(t, lagging, first.next); !slices.Equal(caught.ids, []string{"b"}) || caught.total != 4 || caught.next == "" {
		t.Errorf("once its copy holds b, the lagging listener answers the second page with %v, total %d and next link %q; want b, total 4 and a next link",
			caught.ids, caught.total, caught.next)
	}

	proxy.FreezeServerReplies()
	replica.sessions.Disconnected()
	if ids := readSessionPage(t, lagging, "/v1/sessions").ids; !slices.Equal(ids, []string{"a", "b", "c", "d"}) {
		t.Errorf("a listener whose copy lost its stream lists %v without a limit, want a, b, c and d from the copy", ids)
	}
	refusedSessionsQuery(t, getSessions(t, lagging, "/v1/sessions?limit=1"), "/v1/sessions?limit=1", http.StatusServiceUnavailable, "refilling")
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
	if values := header.Values("Envoy-Total"); values != nil {
		t.Errorf("GET /v1/sessions carries Envoy-Total %q, want none", values)
	}
	if page := readSessionPage(t, server, "/v1/sessions"); !slices.Equal(page.ids, []string{"s1", "s2", "s3"}) {
		t.Fatalf("GET /v1/sessions lists %v, want every session in the order of its id", page.ids)
	}
	for _, target := range []string{"/v1/sessions?machine=test-machine", "/v1/sessions?title=%ZZ&dir=%2Ftest"} {
		if filtered, _ := answer(target); !bytes.Equal(filtered, whole) {
			t.Errorf("GET %s answered\n%s\nwant the bytes GET /v1/sessions answers:\n%s", target, filtered, whole)
		}
	}
	for _, target := range []string{"/v1/sessions?limit=3", "/v1/sessions?limit=1000"} {
		page, header := answer(target)
		if !bytes.Equal(page, whole) {
			t.Errorf("GET %s answered\n%s\nwant the bytes GET /v1/sessions answers:\n%s", target, page, whole)
		}
		if totals := header.Values("Envoy-Total"); !slices.Equal(totals, []string{"3"}) {
			t.Errorf("GET %s carries Envoy-Total %q, want 3", target, totals)
		}
	}
}

func TestAPageTokenCarriesOnlyTheReadItsSelectorsMade(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s1", "s2", "s3", "s4"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id, Dir: "/test/work"})
	}
	server := sessionListServer(t, d)
	token := url.QueryEscape(pageTokenOf(t, readSessionPage(t, server, "/v1/sessions?limit=1&machine=test-machine")))

	for _, test := range []struct {
		query string
		want  []string
		next  bool
	}{
		{"limit=2&machine=test-machine&page_token=" + token, []string{"s2", "s3"}, true},
		{"machine=test-machine&page_token=" + token, []string{"s2", "s3", "s4"}, false},
		{"page_token=" + token + "&subagents=true&untitled=true&machine=test-machine&limit=1", []string{"s2"}, true},
	} {
		target := "/v1/sessions?" + test.query
		if page := readSessionPage(t, server, target); !slices.Equal(page.ids, test.want) || (page.next != "") != test.next || page.total != 4 {
			t.Errorf("GET %s lists %v with total %d and next link %q, want %v, total 4 and a next link %v", target, page.ids, page.total, page.next, test.want, test.next)
		}
	}
	for _, selectors := range []string{
		"",
		"machine=other-machine",
		"machine=test-machine&ids=",
		"machine=test-machine&ids=s2,s3",
		"machine=test-machine&include=unresponsive",
		"machine=test-machine&dir=%2Ftest",
		"machine=test-machine&title=worker",
		"machine=test-machine&subagents=false",
		"machine=test-machine&untitled=false",
		"machine=test-machine&exclude_ids=s9",
	} {
		target := "/v1/sessions?limit=1&" + selectors + "&page_token=" + token
		refusedSessionsQuery(t, getSessions(t, server, target), target, http.StatusBadRequest, "page_token_filters", "page_token")
	}
}

func TestASessionListRefusesAPagingKeyOrTokenItCannotRead(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s1", "s2"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	server := sessionListServer(t, d)
	issued := pageTokenOf(t, readSessionPage(t, server, "/v1/sessions?limit=1"))
	raw, err := base64.RawURLEncoding.DecodeString(issued)
	var fields map[string]any
	if err == nil {
		err = json.Unmarshal(raw, &fields)
	}
	if err != nil {
		t.Fatalf("decode the issued page token %q: %v", issued, err)
	}
	tokenWith := func(change func(map[string]any)) string {
		t.Helper()
		changed := make(map[string]any, len(fields))
		for key, value := range fields {
			changed[key] = value
		}
		change(changed)
		token, err := json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(token)
	}
	replaced := tokenWith(func(token map[string]any) { token["stream"] = 1 })
	streamless := tokenWith(func(token map[string]any) { delete(token, "stream") })
	unsequenced := tokenWith(func(token map[string]any) { delete(token, "applied") })
	encoded := func(token string) string { return base64.RawURLEncoding.EncodeToString([]byte(token)) }

	for _, refused := range []struct {
		query string
		code  string
		key   string
	}{
		{"limit=0", "", "limit"},
		{"limit=1001", "", "limit"},
		{"limit=", "", "limit"},
		{"limit=%ZZ", "", "limit"},
		{"limit=1&limit=2", "", "limit"},
		{"page_token=", "page_token_invalid", "page_token"},
		{"page_token=%ZZ", "page_token_invalid", "page_token"},
		{"page_token=not-a-token%21", "page_token_invalid", "page_token"},
		{"limit=1&page_token=" + issued + "&page_token=" + issued, "page_token_invalid", "page_token"},
		{"page_token=" + encoded(`{"v":2,"after":"s1","selectors":"x","total":2}`), "page_token_invalid", "page_token"},
		{"page_token=" + encoded(`{"v":1,"after":"","selectors":"x","total":2}`), "page_token_invalid", "page_token"},
		{"page_token=" + encoded(`{"v":1,"after":"s1","selectors":"x","total":-1}`), "page_token_invalid", "page_token"},
		{"limit=1&page_token=" + replaced, "page_token_invalid", "page_token"},
		{"limit=1&page_token=" + streamless, "page_token_invalid", "page_token"},
		{"limit=1&page_token=" + unsequenced, "page_token_invalid", "page_token"},
		{"machine=a&machine=b", "", "machine"},
		{"subagents=maybe", "", "subagents"},
		{"subagents=false&subagents=false", "", "subagents"},
		{"untitled=true&untitled=false", "", "untitled"},
		{"limit=50&machine=%ZZ", "", "machine"},
		{"subagents=fals%e", "", "subagents"},
		{"untitled=%ZZ", "", "untitled"},
		{"exclude_ids=s1,%ZZ", "", "exclude_ids"},
	} {
		refusedSessionsQuery(t, getSessionsRaw(t, server, refused.query), "/v1/sessions?"+refused.query, http.StatusBadRequest, refused.code, refused.key)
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

func TestAPrivateProjectsSessionNeitherFillsNorCountsInAPageOfATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const service = "ses_service_for_priv"
	rig := newPrivateRig(t)
	_, intruder := rig.ownedPrivRole(t)
	rig.makePrivate(t, "PRIV")
	rig.serviceSession(t, service)
	target := "/v1/sessions?limit=1&ids=" + privOwner + "," + service
	for _, reader := range []struct {
		name  string
		token string
		want  string
		total string
		next  bool
	}{
		{"the INFRA token", intruder, service, "1", false},
		{"a token naming PRIV (control)", rig.personToken("ses_priv_reader", "INFRA", "PRIV"), privOwner, "2", true},
	} {
		answer := rig.call(t, http.MethodGet, reader.token, target, "")
		rows := listed(t, answer)
		if _, shown := rows[reader.want]; len(rows) != 1 || !shown || answer.Header().Get("Envoy-Total") != reader.total || (answer.Header().Get("Link") != "") != reader.next {
			t.Errorf("%s's GET %s lists %d rows (%s shown: %t) with Envoy-Total %q and Link %q; want only %s, total %s and a next link %t",
				reader.name, target, len(rows), reader.want, shown, answer.Header().Get("Envoy-Total"), answer.Header().Get("Link"), reader.want, reader.total, reader.next)
		}
	}
}

type laggingSessions struct {
	behind  chan jetstream.KeyValueEntry
	deliver chan jetstream.KeyValueEntry
}

func newLaggingSessions() *laggingSessions {
	return &laggingSessions{behind: make(chan jetstream.KeyValueEntry, 16), deliver: make(chan jetstream.KeyValueEntry)}
}

func (l *laggingSessions) wrap(kv jetstream.KeyValue) jetstream.KeyValue {
	return laggingSessionsKV{KeyValue: kv, lag: l}
}

func (l *laggingSessions) forward(ctx context.Context, source <-chan jetstream.KeyValueEntry, updates chan<- jetstream.KeyValueEntry) {
	defer close(updates)
	send := func(entry jetstream.KeyValueEntry) bool {
		select {
		case updates <- entry:
			return true
		case <-ctx.Done():
			return false
		}
	}
	scanning := true
	for {
		select {
		case entry, open := <-source:
			switch {
			case !open:
				return
			case scanning:
				scanning = entry != nil
				if !send(entry) {
					return
				}
			default:
				l.behind <- entry
			}
		case entry := <-l.deliver:
			if !send(entry) {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func (l *laggingSessions) held(t *testing.T, keys ...string) []jetstream.KeyValueEntry {
	t.Helper()
	entries, got := make([]jetstream.KeyValueEntry, 0, len(keys)), make([]string, 0, len(keys))
	for range keys {
		entry := testwait.Receive(t, "the next session entry the lagging copy's consumer holds", l.behind)
		entries, got = append(entries, entry), append(got, entry.Key())
	}
	if !slices.Equal(got, keys) {
		t.Fatalf("the lagging copy's consumer holds entries of %v, want %v", got, keys)
	}
	return entries
}

type laggingSessionsKV struct {
	jetstream.KeyValue
	lag *laggingSessions
}

func (kv laggingSessionsKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	held := &heldScanWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry)}
	go kv.lag.forward(ctx, watcher.Updates(), held.updates)
	return held, nil
}

func replaceSessionWatcher(t *testing.T, d *listenerDeps, wrap func(jetstream.KeyValue) jetstream.KeyValue) {
	t.Helper()
	at := d.sessions.CopyHorizon()
	replaceWatcher(t, d.sessions, "watcher", "session registry", wrap)
	if _, err := d.sessions.WaitCopyHorizon(testwait.Context(t), at); err != nil {
		t.Fatalf("wait for the new session watcher to read the bucket through %+v: %v", at, err)
	}
}

type sessionEntryBehind struct {
	jetstream.KeyValueEntry
	behind uint64
}

func (e sessionEntryBehind) Delta() uint64 { return e.behind }

func TestALaterPageWaitsWhileItsCopyLacksASessionWrittenAgainBehindTheFirstPagesHorizon(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	replica := stalledSessionsReplica(t, d.client, now)
	replica.clock = nil
	register(t, d, "a", session.SessionEntry{MachineID: "test-machine", Title: "worker a"})
	lag := newLaggingSessions()
	replaceSessionWatcher(t, replica, lag.wrap)
	awaitSessionCopy(t, replica, "a")
	register(t, d, "b", session.SessionEntry{MachineID: "test-machine", Title: "worker b"})
	register(t, d, "c", session.SessionEntry{MachineID: "test-machine", Title: "worker c"})
	awaitSessionCopy(t, d, "a", "b", "c")
	current, lagging := sessionListServer(t, d), sessionListServer(t, replica)
	first := readSessionPage(t, current, "/v1/sessions?limit=1")
	if !slices.Equal(first.ids, []string{"a"}) || first.total != 3 || first.next == "" {
		t.Fatalf("the first page of 1 holds %v with total %d and next link %q, want a, total 3 and a next link", first.ids, first.total, first.next)
	}
	register(t, d, "b", session.SessionEntry{MachineID: "test-machine", Title: "worker b, written again"})
	held := lag.held(t, "b", "c", "b")

	lag.deliver <- sessionEntryBehind{held[1], 1}
	testwait.Until(t, "the lagging copy to apply c", func() (uint64, bool) {
		applied := replica.sessions.CopyHorizon().Applied
		return applied, applied >= held[1].Revision()
	})
	awaitSessionCopy(t, replica, "a", "c")
	refusedSessionsQuery(t, getSessions(t, lagging, first.next), first.next, http.StatusServiceUnavailable, "refilling")

	lag.deliver <- sessionEntryBehind{held[2], 0}
	awaitSessionCopy(t, replica, "a", "b", "c")
	pages := append([]sessionPage{first}, readSessionPages(t, lagging, first.next)...)
	if want := [][]string{{"a"}, {"b"}, {"c"}}; !slices.EqualFunc(pageIDs(pages), want, slices.Equal) || !slices.Equal(pageTotals(pages), []int{3, 3, 3}) {
		t.Errorf("once its copy applies b's second entry, the lagging listener answers the pages %v with totals %v; want %v with total 3 on each",
			pageIDs(pages), pageTotals(pages), want)
	}
}

func TestAFirstPagesHorizonHoldsASessionItsListenerWroteBeforeItsWatcherAppliedIt(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	replica := stalledSessionsReplica(t, d.client, now)
	replica.clock = nil
	for _, id := range []string{"a", "c"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	own, other := newLaggingSessions(), newLaggingSessions()
	replaceSessionWatcher(t, d, own.wrap)
	replaceSessionWatcher(t, replica, other.wrap)
	awaitSessionCopy(t, d, "a", "c")
	awaitSessionCopy(t, replica, "a", "c")
	register(t, d, "b", session.SessionEntry{MachineID: "test-machine", Title: "worker b"})
	own.held(t, "b")
	behind := other.held(t, "b")

	first := readSessionPage(t, sessionListServer(t, d), "/v1/sessions?limit=1")
	if !slices.Equal(first.ids, []string{"a"}) || first.total != 3 || first.next == "" {
		t.Fatalf("the first page of 1 holds %v with total %d and next link %q, want a, total 3 and a next link", first.ids, first.total, first.next)
	}
	lagging := sessionListServer(t, replica)
	refusedSessionsQuery(t, getSessions(t, lagging, first.next), first.next, http.StatusServiceUnavailable, "refilling")
	other.deliver <- sessionEntryBehind{behind[0], 0}
	awaitSessionCopy(t, replica, "a", "b", "c")
	pages := append([]sessionPage{first}, readSessionPages(t, lagging, first.next)...)
	if want := [][]string{{"a"}, {"b"}, {"c"}}; !slices.EqualFunc(pageIDs(pages), want, slices.Equal) || !slices.Equal(pageTotals(pages), []int{3, 3, 3}) {
		t.Errorf("once its copy applies b, the other listener answers the pages %v with totals %v; want %v with total 3 on each", pageIDs(pages), pageTotals(pages), want)
	}
}

func TestWhileThePrivateProjectsAreUnknownNoNewSelectorOrCursorTellsOfAHiddenSession(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, entry := range map[string]session.SessionEntry{
		"a":          {MachineID: "box-1", Title: "worker a", Projects: []string{"INFRA"}},
		"b":          {MachineID: "box-1", Title: "worker b", Projects: []string{"PRIV"}},
		"b-subagent": {MachineID: "box-1", Title: "build (@Scout subagent)", Projects: []string{"PRIV"}},
		"b-untitled": {MachineID: "box-1", Projects: []string{"PRIV"}},
		"c":          {MachineID: "box-1", Title: "worker c", Projects: []string{"INFRA"}},
		"d":          {MachineID: "box-1", Title: "worker d", Projects: []string{"INFRA"}},
	} {
		register(t, d, id, entry)
	}
	private := listedCopy("PRIV")
	private.stale = time.Hour
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, private)
	ask := func(target string) *http.Response {
		t.Helper()
		ctx := withBrokerCaller(testwait.Context(t), ciphertoken.Caller{Session: "ses_reader", Projects: []string{"INFRA"}})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil))
		return response.Result()
	}
	first := sessionPageOf(t, ask("/v1/sessions?limit=2"), "/v1/sessions?limit=2")
	if !slices.Equal(first.ids, []string{"a", "c"}) || first.total != 3 || first.next == "" {
		t.Fatalf("an INFRA caller's first page of 2 holds %v with total %d and next link %q, want a and c, total 3 and a next link", first.ids, first.total, first.next)
	}

	private.stale = 0
	for _, target := range []string{
		"/v1/sessions?ids=b&machine=box-1&limit=1",
		"/v1/sessions?ids=b&machine=box-2&limit=1",
		"/v1/sessions?ids=b&machine=box-2",
		"/v1/sessions?ids=b&exclude_ids=b&limit=1",
		"/v1/sessions?ids=b-untitled&untitled=false&limit=1",
		"/v1/sessions?ids=b-subagent&subagents=false",
		first.next,
	} {
		response := ask(target)
		var answer listenerwire.EdgeRefusal
		err := json.NewDecoder(response.Body).Decode(&answer)
		response.Body.Close()
		if response.StatusCode != http.StatusServiceUnavailable || err != nil || answer.Reason != "private_projects_unknown" {
			t.Errorf("while the private projects are unknown, an INFRA caller's GET %s answers %d %+v (%v); want 503 private_projects_unknown,"+
				" the answer whether or not its selectors and cursor keep the PRIV sessions", target, response.StatusCode, answer, err)
		}
	}
}

type boundHook struct {
	askedAt, endedAt int
	asked, ended     int
	hook             func()
}

func (c *boundHook) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	c.asked++
	if c.asked == c.askedAt {
		c.fire()
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	return ctx, func() {
		cancel()
		c.ended++
		if c.ended == c.endedAt {
			c.fire()
		}
	}
}

func (c *boundHook) fire() {
	if hook := c.hook; hook != nil {
		c.hook = nil
		hook()
	}
}

func TestAPageWhoseSessionBucketIsReplacedWhileItIsReadAnswersFromNeitherBucket(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		first  bool
		hook   boundHook
		status int
		code   string
		want   []string
	}{
		{"a later page, replaced after its wait and before its list", false, boundHook{endedAt: 1}, http.StatusBadRequest, "page_token_invalid", []string{"page_token"}},
		{"a first page, replaced after its list and before its horizon", true, boundHook{askedAt: 2}, http.StatusServiceUnavailable, "refilling", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			d, _ := stalledSessionsRig(t)
			d.clock = nil
			for _, id := range []string{"a", "b", "c"} {
				register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "original " + id})
			}
			const firstTarget = "/v1/sessions?limit=1"
			server := sessionListServer(t, d)
			first := readSessionPage(t, server, firstTarget)
			if !slices.Equal(first.ids, []string{"a"}) || first.total != 3 || first.next == "" {
				t.Fatalf("the original bucket's first page of 1 holds %v with total %d and next link %q, want a, total 3 and a next link", first.ids, first.total, first.next)
			}
			replaced := false
			clk := test.hook
			clk.hook = func() {
				js := d.client.JS()
				if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
					t.Fatalf("delete the session bucket: %v", err)
				}
				testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
				if err := d.sessions.Rewatch(testwait.Context(t), d.client.Conn); err != nil {
					t.Fatalf("watch the replaced session bucket: %v", err)
				}
				for _, id := range []string{"c", "d"} {
					register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "replacement " + id})
				}
				awaitSessionCopy(t, d, "c", "d")
				replaced = true
			}
			target := first.next
			if test.first {
				target = firstTarget
			}
			reply := httptest.NewRecorder()
			sessionsHandler(&clk, d.registry, d.sessions, nil, nil).ServeHTTP(reply, httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, target, nil))
			if !replaced {
				t.Fatalf("GET %s answered %d before the session bucket was replaced", target, reply.Code)
			}
			refusedSessionsQuery(t, reply.Result(), target, test.status, test.code, test.want...)
			if again := readSessionPage(t, server, firstTarget); !slices.Equal(again.ids, []string{"c"}) || again.total != 2 {
				t.Errorf("the replacement bucket's first page of 1 holds %v with total %d, want c and total 2", again.ids, again.total)
			}
		})
	}
}
