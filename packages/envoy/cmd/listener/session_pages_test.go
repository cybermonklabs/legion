package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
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

func TestAnUnlimitedSessionListAnswersEachSessionOnceWhileSessionsRegisterAndLeave(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	stayed := []string{"s1", "s2", "s3", "s4", "s5", "s6"}
	for _, id := range stayed {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	awaitSessionCopy(t, d, stayed...)
	server := sessionListServer(t, d)
	churned := make(chan struct{})
	defer func() { <-churned }()
	go func() {
		defer close(churned)
		for i := range 20 {
			id := fmt.Sprintf("s%d-churn", i%6+1)
			if err := d.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id}); err != nil {
				t.Errorf("register %s: %v", id, err)
				return
			}
			if err := d.sessions.Delete(testwait.Context(t), id); err != nil {
				t.Errorf("delete %s: %v", id, err)
				return
			}
		}
	}()
	for range 10 {
		page := readSessionPage(t, server, "/v1/sessions")
		once := slices.Compact(slices.Clone(page.ids))
		missing := slices.DeleteFunc(slices.Clone(stayed), func(id string) bool { return slices.Contains(page.ids, id) })
		if !slices.IsSorted(page.ids) || len(once) != len(page.ids) || len(missing) > 0 || page.total != noTotal || page.next != "" {
			t.Fatalf("GET /v1/sessions, read while sessions registered and left, lists %v with total %d and Link %q; want each session once in the order"+
				" of its id, %v among them, and neither a total nor a Link", page.ids, page.total, page.next, stayed)
		}
	}
}

func TestABoundedSessionListAnswersItsFirstRowsAndTotalAndNoLink(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s4", "s2", "s5", "s1", "s3"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	server := sessionListServer(t, d)
	all := []string{"s1", "s2", "s3", "s4", "s5"}
	for _, test := range []struct {
		target string
		want   []string
	}{
		{"/v1/sessions?limit=2", []string{"s1", "s2"}},
		{"/v1/sessions?limit=1", []string{"s1"}},
		{"/v1/sessions?limit=5", all},
		{"/v1/sessions?limit=1000", all},
		{"/v1/sessions?limit=2&page_token=eyJhZnRlciI6InMyIn0", []string{"s1", "s2"}},
		{"/v1/sessions?page_token=s2&limit=2&cursor=s2", []string{"s1", "s2"}},
	} {
		if page := readSessionPage(t, server, test.target); !slices.Equal(page.ids, test.want) || page.total != 5 || page.next != "" {
			t.Errorf("GET %s lists %v with total %d and Link %q; want %v, total 5 and no Link", test.target, page.ids, page.total, page.next, test.want)
		}
	}
}

func TestAFilteredBoundedSessionListCountsOnlyTheSessionsItsSelectorsKeep(t *testing.T) {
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
	if !slices.Equal(unfiltered.ids, []string{"a1", "a2", "a3"}) || unfiltered.total != 8 || unfiltered.next != "" {
		t.Fatalf("the unfiltered list of 3 holds %v with total %d and Link %q, want a1, a2 and a3, which the selectors below leave out, total 8 and no Link",
			unfiltered.ids, unfiltered.total, unfiltered.next)
	}
	const selectors = "machine=test-machine&subagents=false&untitled=false&exclude_ids=a4"
	for _, test := range []struct {
		target string
		want   []string
		total  int
	}{
		{"/v1/sessions?limit=1&" + selectors, []string{"b1"}, 3},
		{"/v1/sessions?limit=2&" + selectors, []string{"b1", "b3"}, 3},
		{"/v1/sessions?" + selectors, []string{"b1", "b3", "c1"}, noTotal},
	} {
		if page := readSessionPage(t, server, test.target); !slices.Equal(page.ids, test.want) || page.total != test.total || page.next != "" {
			t.Errorf("GET %s lists %v with total %d and Link %q, want %v, total %d and no Link", test.target, page.ids, page.total, page.next, test.want, test.total)
		}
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
			t.Errorf("GET %s lists %v with Link %q and total %d, want %v with neither a Link nor a total", target, page.ids, page.next, page.total, test.want)
		}
		bounded := "/v1/sessions?limit=1000&" + test.query
		if page := readSessionPage(t, server, bounded); !slices.Equal(page.ids, test.want) || page.next != "" || page.total != len(test.want) {
			t.Errorf("GET %s lists %v with Link %q and total %d, want %v with total %d and no Link", bounded, page.ids, page.next, page.total, test.want, len(test.want))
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

func TestASessionListRefusesALimitOrSelectorItCannotRead(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s1", "s2"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	server := sessionListServer(t, d)
	for _, refused := range []struct {
		query string
		key   string
	}{
		{"limit=0", "limit"},
		{"limit=1001", "limit"},
		{"limit=", "limit"},
		{"limit=%ZZ", "limit"},
		{"limit=1&limit=2", "limit"},
		{"machine=a&machine=b", "machine"},
		{"subagents=maybe", "subagents"},
		{"subagents=false&subagents=false", "subagents"},
		{"untitled=true&untitled=false", "untitled"},
		{"limit=50&machine=%ZZ", "machine"},
		{"subagents=fals%e", "subagents"},
		{"untitled=%ZZ", "untitled"},
		{"exclude_ids=s1,%ZZ", "exclude_ids"},
	} {
		refusedSessionsQuery(t, getSessionsRaw(t, server, refused.query), "/v1/sessions?"+refused.query, http.StatusBadRequest, "", refused.key)
	}
}

func TestAnEdgeCallersListHoldsOnlyTheSessionsItMaySee(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, project := range map[string]string{"a": "OUT", "b": "OTHER", "c": "OTHER", "d": "OUT"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id, Projects: []string{project}})
	}
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil)
	for _, test := range []struct {
		target string
		want   []string
		total  int
	}{
		{"/v1/sessions?limit=1", []string{"a"}, 2},
		{"/v1/sessions?limit=2", []string{"a", "d"}, 2},
		{"/v1/sessions", []string{"a", "d"}, noTotal},
		{"/v1/sessions?limit=1&machine=test-machine&subagents=false", []string{"a"}, 2},
	} {
		page := sessionPageOf(t, filteredQueryAtEdge(t, handler, test.target, "a", "OUT").Result(), test.target)
		if !slices.Equal(page.ids, test.want) || page.total != test.total || page.next != "" {
			t.Errorf("an edge caller of project OUT reads GET %s as %v with total %d and Link %q, want %v, total %d and no Link",
				test.target, page.ids, page.total, page.next, test.want, test.total)
		}
	}
}

func TestAPrivateProjectsSessionNeitherFillsNorCountsInABoundedListOfATokenThatDoesNotNameIt(t *testing.T) {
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
	}{
		{"the INFRA token", intruder, service, "1"},
		{"a token naming PRIV (control)", rig.personToken("ses_priv_reader", "INFRA", "PRIV"), privOwner, "2"},
	} {
		answer := rig.call(t, http.MethodGet, reader.token, target, "")
		rows := listed(t, answer)
		if _, shown := rows[reader.want]; len(rows) != 1 || !shown || answer.Header().Get("Envoy-Total") != reader.total || answer.Header().Values("Link") != nil {
			t.Errorf("%s's GET %s lists %d rows (%s shown: %t) with Envoy-Total %q and Link %q; want only %s, total %s and no Link",
				reader.name, target, len(rows), reader.want, shown, answer.Header().Get("Envoy-Total"), answer.Header().Get("Link"), reader.want, reader.total)
		}
	}
}

func privateListReader(t *testing.T, d *listenerDeps, private *privateProjects) func(target string, projects ...string) *httptest.ResponseRecorder {
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, private)
	return func(target string, projects ...string) *httptest.ResponseRecorder {
		t.Helper()
		ctx := withBrokerCaller(testwait.Context(t), ciphertoken.Caller{Session: "ses_reader", Projects: projects})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil))
		return response
	}
}

func TestWhileThePrivateProjectsAreUnknownNoNewSelectorTellsOfAHiddenSession(t *testing.T) {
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
	ask := privateListReader(t, d, private)
	first := sessionPageOf(t, ask("/v1/sessions?limit=2", "INFRA").Result(), "/v1/sessions?limit=2")
	if !slices.Equal(first.ids, []string{"a", "c"}) || first.total != 3 || first.next != "" {
		t.Fatalf("while the private projects are known, an INFRA caller's list of 2 holds %v with total %d and Link %q, want a and c, total 3 and no Link", first.ids, first.total, first.next)
	}

	private.stale = 0
	for _, target := range []string{
		"/v1/sessions?ids=b&machine=box-1&limit=1",
		"/v1/sessions?ids=b&machine=box-2&limit=1",
		"/v1/sessions?ids=b&machine=box-2",
		"/v1/sessions?ids=b&exclude_ids=b&limit=1",
		"/v1/sessions?ids=b-untitled&untitled=false&limit=1",
		"/v1/sessions?ids=b-subagent&subagents=false",
		"/v1/sessions?limit=2",
	} {
		requirePrivateProjectsUnknown(t, ask(target, "INFRA"), "while the private projects are unknown, an INFRA caller's GET "+target+", whether or not its selectors keep the PRIV sessions,")
	}
}

func TestWhileThePrivateProjectsAreUnknownNoNewSelectorOrLimitPassesOverAShownSessionsPrivateRoleOrTopic(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, entry := range map[string]session.SessionEntry{
		"a": {MachineID: "box-1", Title: "worker a", Projects: []string{"INFRA"}},
		"r": {MachineID: "box-2", Projects: []string{"INFRA"}},
		"t": {MachineID: "box-2", Title: "build (@Scout subagent)", Projects: []string{"INFRA"}},
	} {
		register(t, d, id, entry)
	}
	claimRoles(t, d.registry, "r", privRole)
	if _, err := d.registry.Upsert(store.Interest{SessionID: "t", MachineID: "box-2"}, []string{privTopic}); err != nil {
		t.Fatalf("subscribe t to %s: %v", privTopic, err)
	}
	private := listedCopy("PRIV")
	private.stale = time.Hour
	ask := privateListReader(t, d, private)
	testwait.Until(t, "a caller naming PRIV to see r's PRIV role and t's PRIV topic", func() (error, bool) {
		rows := listed(t, ask("/v1/sessions", "INFRA", "PRIV"))
		return nil, slices.Contains(rows["r"].Roles, privRole) && slices.Contains(rows["t"].Topics, privTopic)
	})
	if rows := listed(t, ask("/v1/sessions", "INFRA")); len(rows) != 3 || slices.Contains(rows["r"].Roles, privRole) || slices.Contains(rows["t"].Topics, privTopic) {
		t.Fatalf("while the private projects are known, an INFRA caller's list holds %+v; want a, r and t, without r's PRIV role or t's PRIV topic", rows)
	}

	private.stale = 0
	if rows := listed(t, ask("/v1/sessions?ids=a", "INFRA")); len(rows) != 1 || rows["a"].SessionID != "a" {
		t.Fatalf("while the private projects are unknown, an INFRA caller's GET /v1/sessions?ids=a holds %+v; want a alone", rows)
	}
	for _, target := range []string{
		"/v1/sessions",
		"/v1/sessions?limit=1",
		"/v1/sessions?ids=a,r&limit=1",
		"/v1/sessions?machine=box-1",
		"/v1/sessions?exclude_ids=r,t",
		"/v1/sessions?ids=a,t&subagents=false",
		"/v1/sessions?ids=a,r&untitled=false",
	} {
		requirePrivateProjectsUnknown(t, ask(target, "INFRA"), "while the private projects are unknown, an INFRA caller's GET "+target+", whether or not its selectors or limit keep r and t,")
	}
}
