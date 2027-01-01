package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const noTotal = -1

type sessionPage struct {
	ids   []string
	total int
}

func sessionListServer(t *testing.T, d *listenerDeps) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(v1Routes(t, d))
	t.Cleanup(server.Close)
	return server
}

func getSessions(t *testing.T, server *httptest.Server, target string) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("GET %.80s: %v", target, err)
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
	if links := header.Values("Link"); links != nil {
		t.Fatalf("GET %s carries Link %q, want none", target, links)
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

type pausedListClock struct {
	clock.Timeouts
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (c *pausedListClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.once.Do(func() {
		close(c.entered)
		<-c.release
	})
	return c.Timeouts.WithTimeout(ctx, d)
}

func TestAnUnlimitedSessionListAnswersTheCopyItReadWhileSessionsRegisterAndLeave(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s1", "s2", "s3"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	awaitSessionCopy(t, d, "s1", "s2", "s3")
	resume, release := newRelease(t)
	defer release()
	pause := &pausedListClock{Timeouts: clock.Real(), entered: make(chan struct{}), release: resume}
	server := httptest.NewServer(sessionsHandler(pause, d.registry, d.sessions, nil, nil))
	t.Cleanup(server.Close)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/v1/sessions", nil)
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		response *http.Response
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := server.Client().Do(request)
		answered <- answer{response, err}
	}()
	testwait.Receive(t, "the list to read the session copy", pause.entered)
	if err := d.sessions.Delete(testwait.Context(t), "s2"); err != nil {
		t.Fatalf("delete s2: %v", err)
	}
	register(t, d, "s4", session.SessionEntry{MachineID: "test-machine", Title: "worker s4"})
	awaitSessionCopy(t, d, "s1", "s3", "s4")
	release()
	inFlight := testwait.Receive(t, "the list read before s2 left and s4 came to answer", answered)
	if inFlight.err != nil {
		t.Fatalf("GET /v1/sessions: %v", inFlight.err)
	}
	if page := sessionPageOf(t, inFlight.response, "/v1/sessions"); !slices.Equal(page.ids, []string{"s1", "s2", "s3"}) || page.total != noTotal {
		t.Errorf("GET /v1/sessions, which read the copy before s2 left and s4 came, lists %v with total %d; want s1, s2 and s3 and no total", page.ids, page.total)
	}
	if page := readSessionPage(t, server, "/v1/sessions"); !slices.Equal(page.ids, []string{"s1", "s3", "s4"}) || page.total != noTotal {
		t.Errorf("GET /v1/sessions after the change lists %v with total %d; want s1, s3 and s4 and no total", page.ids, page.total)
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
	} {
		if page := readSessionPage(t, server, test.target); !slices.Equal(page.ids, test.want) || page.total != 5 {
			t.Errorf("GET %s lists %v with total %d; want %v and total 5", test.target, page.ids, page.total, test.want)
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
	if !slices.Equal(unfiltered.ids, []string{"a1", "a2", "a3"}) || unfiltered.total != 8 {
		t.Fatalf("the unfiltered list of 3 holds %v with total %d, want a1, a2 and a3, which the selectors below leave out, and total 8",
			unfiltered.ids, unfiltered.total)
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
		if page := readSessionPage(t, server, test.target); !slices.Equal(page.ids, test.want) || page.total != test.total {
			t.Errorf("GET %s lists %v with total %d, want %v and total %d", test.target, page.ids, page.total, test.want, test.total)
		}
	}
}

func TestEachSessionSelectorLeavesOutOnlyTheSessionsItNames(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, entry := range map[string]session.SessionEntry{
		"host":          {MachineID: "listener-1", Host: "box-1", Title: "on box-1 by its host", Dir: "/x/host"},
		"machine":       {MachineID: "box-1", Title: "on box-1 by its machine"},
		"other":         {MachineID: "box-2", Title: "on box-2", Dir: "/x/other"},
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
		{"dir=x&machine=box-2", []string{"other"}},
	} {
		target := "/v1/sessions?" + test.query
		if page := readSessionPage(t, server, target); !slices.Equal(page.ids, test.want) || page.total != noTotal {
			t.Errorf("GET %s lists %v with total %d, want %v and no total", target, page.ids, page.total, test.want)
		}
		bounded := "/v1/sessions?limit=1000&" + test.query
		if page := readSessionPage(t, server, bounded); !slices.Equal(page.ids, test.want) || page.total != len(test.want) {
			t.Errorf("GET %s lists %v with total %d, want %v and total %d", bounded, page.ids, page.total, test.want, len(test.want))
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

func TestASessionListRefusesAQueryItCannotReadWhole(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s1", "s2"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	server := sessionListServer(t, d)
	for _, refused := range []struct {
		target   string
		expected []string
	}{
		{"/v1/sessions?limit=1001", []string{"limit"}},
		{"/v1/sessions?limit=1" + strings.Repeat("&", 10000), nil},
		{"/v1/sessions?machine=", []string{"machine"}},
	} {
		refusedSessionsQuery(t, getSessions(t, server, refused.target), fmt.Sprintf("%.80s", refused.target), http.StatusBadRequest, "", refused.expected...)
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
		if !slices.Equal(page.ids, test.want) || page.total != test.total {
			t.Errorf("an edge caller of project OUT reads GET %s as %v with total %d, want %v and total %d",
				test.target, page.ids, page.total, test.want, test.total)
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

func TestAHiddenSessionThatSortsFirstTakesNoPlaceInABoundedList(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	register(t, rig.deps, "a-priv", session.SessionEntry{MachineID: "test-machine", Title: "worker a-priv", Projects: []string{"PRIV"}})
	for _, id := range []string{"b1", "b2", "b3"} {
		register(t, rig.deps, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id, Projects: []string{"INFRA"}})
	}
	for _, reader := range []struct {
		name    string
		token   string
		bounded []string
		total   int
		whole   []string
	}{
		{"the INFRA token", rig.personToken("ses_reader", "INFRA"), []string{"b1", "b2", "b3"}, 3, []string{"b1", "b2", "b3"}},
		{"a token naming PRIV (control)", rig.personToken("ses_priv_reader", "INFRA", "PRIV"), []string{"a-priv", "b1", "b2"}, 4, []string{"a-priv", "b1", "b2", "b3"}},
	} {
		for _, test := range []struct {
			target string
			want   []string
			total  int
		}{
			{"/v1/sessions?limit=3", reader.bounded, reader.total},
			{"/v1/sessions", reader.whole, noTotal},
		} {
			page := sessionPageOf(t, rig.call(t, http.MethodGet, reader.token, test.target, "").Result(), test.target)
			if !slices.Equal(page.ids, test.want) || page.total != test.total {
				t.Errorf("%s's GET %s lists %v with total %d, want %v and total %d (-1 is no Envoy-Total)",
					reader.name, test.target, page.ids, page.total, test.want, test.total)
			}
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
	if !slices.Equal(first.ids, []string{"a", "c"}) || first.total != 3 {
		t.Fatalf("while the private projects are known, an INFRA caller's list of 2 holds %v with total %d, want a and c and total 3", first.ids, first.total)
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
