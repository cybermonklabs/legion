package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type fakeRoster struct {
	mu        sync.Mutex
	sessions  map[string][]string
	lookups   atomic.Int32
	down      atomic.Bool
	refilling atomic.Bool
}

func (r *fakeRoster) set(sessionID string, roles ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions == nil {
		r.sessions = map[string][]string{}
	}
	r.sessions[sessionID] = append([]string{}, roles...)
}

func (r *fakeRoster) end(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, sessionID)
}

func routeStatusServer(t *testing.T, roster *fakeRoster) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, served := cachedRouteStatusServer(t, roster)
	served.rosters.ttl, served.rosters.silenceTTL = 0, 0
	return handler, database
}

func cachedRouteStatusServer(t *testing.T, roster *fakeRoster) (http.Handler, *store.Store, *server) {
	t.Helper()
	return cachedRouteStatusServerOn(t, roster, nil)
}

func cachedRouteStatusServerOn(t *testing.T, roster *fakeRoster, database *store.Store) (http.Handler, *store.Store, *server) {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		roster.lookups.Add(1)
		if roster.down.Load() {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			return
		}
		if roster.refilling.Load() {
			answerListRefilling(w, "7")
			return
		}
		roster.mu.Lock()
		rows := make([]map[string]any, 0, len(roster.sessions))
		for id, roles := range roster.sessions {
			rows = append(rows, map[string]any{"session_id": id, "title": "worker " + id, "roles": roles})
		}
		roster.mu.Unlock()
		_ = json.NewEncoder(w).Encode(rows)
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{store: database, envoyURL: listener.URL, clock: clocktest.Held()})
	return handler, database, served
}

type routedIssue struct {
	Key               string  `json:"key"`
	Route             *string `json:"route"`
	RouteStatus       *string `json:"route_status"`
	RouteHolder       *string `json:"route_holder"`
	RouteStatusReason *string `json:"route_status_reason"`
}

func reachText(status, holder *string) string {
	text := func(value *string) string {
		if value == nil {
			return "null"
		}
		return *value
	}
	return text(status) + " " + text(holder)
}

func routedIssueKey(t *testing.T, handler http.Handler, route string) string {
	t.Helper()
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice")
	if project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "Routed work", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := decodeBody[routedIssue](t, created).Key
	if route != "" {
		routed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"route": route}, "alice")
		if routed.Code != http.StatusOK {
			t.Fatalf("route %s to %s: status=%d body=%s", key, route, routed.Code, routed.Body.String())
		}
	}
	if pinned := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
		t.Fatalf("pin %s: status=%d body=%s", key, pinned.Code, pinned.Body.String())
	}
	return key
}

func requireReach(t *testing.T, handler http.Handler, key, status, holder, reason string) {
	t.Helper()
	orNull := func(value string) string {
		if value == "" {
			return "null"
		}
		return value
	}
	text := func(value *string) string {
		if value == nil {
			return "null"
		}
		return *value
	}
	want := "route_status=" + orNull(status) + " route_holder=" + orNull(holder) + " route_status_reason=" + orNull(reason)
	reads := func(issue routedIssue) string {
		return "route_status=" + text(issue.RouteStatus) + " route_holder=" + text(issue.RouteHolder) +
			" route_status_reason=" + text(issue.RouteStatusReason)
	}
	detail := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, detail.Code, detail.Body.String())
	}
	if got := reads(decodeBody[routedIssue](t, detail)); got != want {
		t.Fatalf("GET /issues/%s reads %s, want %s", key, got, want)
	}
	for _, listing := range []string{"project=TEST", "pinned=true"} {
		list := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+listing, nil, "alice")
		if list.Code != http.StatusOK {
			t.Fatalf("list issues ?%s: status=%d body=%s", listing, list.Code, list.Body.String())
		}
		rows := decodeBody[[]routedIssue](t, list)
		row := slices.IndexFunc(rows, func(issue routedIssue) bool { return issue.Key == key })
		if row < 0 {
			t.Fatalf("?%s has no row for %s", listing, key)
		}
		if got := reads(rows[row]); got != want {
			t.Fatalf("the ?%s row for %s reads %s, want %s", listing, key, got, want)
		}
	}
}

func TestRoleRouteReadsNoHolderUntilASessionClaimsTheRole(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-other", "reviewer")
	handler, _ := routeStatusServer(t, roster)
	key := routedIssueKey(t, handler, "role:sre")

	requireReach(t, handler, key, "no_holder", "", "")

	roster.set("ses-sre", "sre")
	requireReach(t, handler, key, "live", "ses-sre", "")

	roster.end("ses-sre")
	requireReach(t, handler, key, "no_holder", "", "")
}

func TestSessionRouteReadsLiveOnlyWhileTheSessionIsListed(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-worker")
	handler, _ := routeStatusServer(t, roster)
	key := routedIssueKey(t, handler, "session:ses-worker")

	requireReach(t, handler, key, "live", "ses-worker", "")

	roster.end("ses-worker")
	requireReach(t, handler, key, "no_holder", "", "")
}

func TestRouteStatusIsUnknownWhenTheListenerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, _ := routeStatusServer(t, roster)
	key := routedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "live", "ses-sre", "")

	roster.down.Store(true)
	requireReach(t, handler, key, "unknown", "", "unreachable")
}

// While the listener refuses its list as refilling, the role's holder is still running: the
// route reads unknown with the reason, never no_holder, and reads live again once the list is
// back.
func TestRouteStatusIsUnknownWhileTheListenerRefills(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, _ := routeStatusServer(t, roster)
	key := routedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "live", "ses-sre", "")

	roster.refilling.Store(true)
	requireReach(t, handler, key, "unknown", "", "refilling")

	roster.refilling.Store(false)
	requireReach(t, handler, key, "live", "ses-sre", "")
}

func TestRouteStatusIsUnknownWithoutAConfiguredListener(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	key := routedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "unknown", "", "unreachable")
}

// An issue with no route has no route_status, whichever way it is read, and the reads that judge
// no route cost no listener call: the detail and the page of a listing (readIssueListing reads the
// roster only for a routed row). The unpaged listings (`?project=TEST`, the pinned list) stream,
// and a stream resolves the roster once before it holds its connection, whether or not a row is
// routed (routeRosterOrUnknown; the plan's decision "The roster of a streamed listing",
// dispatch://INFRA-7548/comment/cf63abcf-596d-4120-b066-ffdedb88b970): each of those
// two reads makes one listener call, where the TTLs of this server are zero, and shows the issue
// with a null route_status as before.
func TestUnroutedIssueHasNoRouteStatusAndCostsNoListenerCall(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	handler, _ := routeStatusServer(t, roster)
	key := routedIssueKey(t, handler, "")

	before := roster.lookups.Load()
	detail := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, detail.Code, detail.Body.String())
	}
	page := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&limit=50", nil, "alice")
	if page.Code != http.StatusOK {
		t.Fatalf("list issues ?project=TEST&limit=50: status=%d body=%s", page.Code, page.Body.String())
	}
	if calls := roster.lookups.Load() - before; calls != 0 {
		t.Fatalf("reading an unrouted issue's detail and page made %d listener calls, want 0", calls)
	}

	before = roster.lookups.Load()
	requireReach(t, handler, key, "", "", "")
	if calls := roster.lookups.Load() - before; calls != 2 {
		t.Fatalf("reading an unrouted issue's detail and its two streamed listings made %d listener calls, want 2: one resolution before each stream", calls)
	}
}

func seedRoutedIssues(t *testing.T, handler http.Handler, database *store.Store, count int) {
	t.Helper()
	routedIssueKey(t, handler, "")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, status, created_by, rank, route)
		select 'TEST-' || (n + 100), 'TEST', n + 100, 'Seeded ' || n, 'todo', '{"kind":"user","id":"alice"}',
		       lpad(n::text, 6, '0'),
		       case n % 3 when 0 then 'role:sre' when 1 then 'role:platform-po' else 'session:ses-gone' end
		from generate_series(1, $1) as n
	`, count); err != nil {
		t.Fatalf("seed %d routed issues: %v", count, err)
	}
}

func TestIssueListResolvesEveryRouteWithOneListenerCall(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, database := routeStatusServer(t, roster)
	seedRoutedIssues(t, handler, database, 200)
	before := roster.lookups.Load()

	list := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if list.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", list.Code, list.Body.String())
	}
	if calls := roster.lookups.Load() - before; calls != 1 {
		t.Fatalf("listing 200 routed issues made %d listener calls, want exactly 1", calls)
	}
	counts := map[string]int{}
	for _, row := range decodeBody[[]routedIssue](t, list) {
		if row.Route == nil {
			continue
		}
		counts[*row.Route+" "+reachText(row.RouteStatus, row.RouteHolder)]++
	}
	want := map[string]int{
		"role:sre live ses-sre":           66,
		"role:platform-po no_holder null": 67,
		"session:ses-gone no_holder null": 67,
	}
	if len(counts) != len(want) {
		t.Fatalf("route reach counts = %v, want %v", counts, want)
	}
	for shape, count := range want {
		if counts[shape] != count {
			t.Fatalf("route reach counts = %v, want %v", counts, want)
		}
	}
}

func TestRouteStatusFilterListsOnlyOpenIssuesInThatState(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, _ := routeStatusServer(t, roster)
	unheld := routedIssueKey(t, handler, "role:platform-po")
	held := routedIssueKey(t, handler, "role:sre")
	gone := routedIssueKey(t, handler, "session:ses-gone")
	routedIssueKey(t, handler, "")
	closed := routedIssueKey(t, handler, "role:platform-po")
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]string{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, response.Code, response.Body.String())
	}

	type filtered struct {
		keys    []string
		reasons map[string]int
	}
	list := func(filter string) filtered {
		t.Helper()
		before := roster.lookups.Load()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status="+filter, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("filter %s: status=%d body=%s", filter, response.Code, response.Body.String())
		}
		if calls := roster.lookups.Load() - before; calls != 1 {
			t.Fatalf("filter %s made %d listener calls, want 1", filter, calls)
		}
		got := filtered{reasons: map[string]int{}}
		for _, row := range decodeBody[[]routedIssue](t, response) {
			if row.RouteStatus == nil || *row.RouteStatus != filter {
				t.Fatalf("filter %s returned %s", filter, row.Key)
			}
			got.keys = append(got.keys, row.Key)
			reason := "null"
			if row.RouteStatusReason != nil {
				reason = *row.RouteStatusReason
			}
			got.reasons[reason]++
		}
		sort.Strings(got.keys)
		return got
	}
	keys := func(filter string) []string {
		t.Helper()
		return list(filter).keys
	}
	want := []string{unheld, gone}
	sort.Strings(want)
	if got := keys("no_holder"); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("route_status=no_holder returned %v, want %v", got, want)
	}
	if got := keys("live"); len(got) != 1 || got[0] != held {
		t.Fatalf("route_status=live returned %v, want [%s]", got, held)
	}

	invalid := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status=held", nil, "alice")
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("route_status=held: status=%d body=%s, want 400", invalid.Code, invalid.Body.String())
	}

	roster.down.Store(true)
	blind := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status=no_holder", nil, "alice")
	if blind.Code != http.StatusServiceUnavailable || !strings.Contains(blind.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("route_status=no_holder with the listener down: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", blind.Code, blind.Body.String())
	}
	if got := list("unknown"); len(got.keys) != 3 || got.reasons["unreachable"] != 3 {
		t.Fatalf("route_status=unknown with the listener down returned %v, want the three open routed issues, each unreachable", got)
	}

	roster.down.Store(false)
	roster.refilling.Store(true)
	for _, filter := range []string{"no_holder", "live"} {
		refused := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status="+filter, nil, "alice")
		requireEnvoyRefilling(t, refused, "7")
	}
	if got := list("unknown"); len(got.keys) != 3 || got.reasons["refilling"] != 3 {
		t.Fatalf("route_status=unknown while the listener refills returned %v, want the three open routed issues, each refilling", got)
	}
}

func stateRosterServer(t *testing.T, rows []map[string]any) *server {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		answer := rows
		if r.URL.Query().Get("include") != "unresponsive" {
			answer = nil
			for _, row := range rows {
				if row["state"] == "live" {
					answer = append(answer, row)
				}
			}
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	testcleanup.Add(t, listener.Close)
	held := clocktest.Held()
	return &server{deps: Deps{Envoy: envoy.New(listener.URL, envoy.WithClock(held)), Clock: held}, lifetime: context.Background()}
}

func listedRoster(t *testing.T, served *server) routeRoster {
	t.Helper()
	var listed routeRoster
	testwait.Returns(t, "the listener's answer to the roster read", func() {
		listed = served.listRouteRoster(context.Background())
	})
	return listed
}

// A session past its live window still holds its role and still receives: what is sent to it is
// stored and waits. So a route to it reads holder_unresponsive, naming that holder, and neither
// live (which would promise a session that answers now) nor no_holder (which the owner audit
// reads as "nobody is working this", and which would have a person hand the work to someone
// else). Both kinds of route answer the same way, since both reach one session.
func TestRouteReachNamesAnUnresponsiveHolderRatherThanDroppingIt(t *testing.T) {
	t.Parallel()
	served := stateRosterServer(t, []map[string]any{
		{"session_id": "ses-live", "state": "live", "last_seen": 1700000000000, "roles": []string{"legion-merger"}},
		{"session_id": "ses-stalled", "state": "unresponsive", "last_seen": 1699999000000, "roles": []string{"legion-planner"}},
	})
	roster := listedRoster(t, served)
	if !roster.answered {
		t.Fatalf("the roster did not answer: %v", roster.err)
	}
	for _, tc := range []struct {
		route  string
		status string
		holder string
	}{
		{route: "session:ses-stalled", status: "holder_unresponsive", holder: "ses-stalled"},
		{route: "role:legion-planner", status: "holder_unresponsive", holder: "ses-stalled"},
		{route: "session:ses-live", status: "live", holder: "ses-live"},
		{route: "role:legion-merger", status: "live", holder: "ses-live"},
		{route: "session:ses-ended", status: "no_holder", holder: "null"},
		{route: "role:legion-nobody", status: "no_holder", holder: "null"},
	} {
		reach := roster.reach(&tc.route)
		if got, want := reachText(reach.RouteStatus, reach.RouteHolder), tc.status+" "+tc.holder; got != want {
			t.Errorf("%s reaches %s, want %s", tc.route, got, want)
		}
	}
}

// The route_status filter takes the new state by name, so a reader can list exactly the issues
// whose holder has stopped answering - and no_holder, which is the filter an audit uses to find
// unworked issues, keeps excluding them.
func TestRouteStatusFilterTakesHolderUnresponsive(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"live", "holder_unresponsive", "no_holder", "unknown", ""} {
		if got, err := parseRouteStatusFilter(value); err != nil || got != value {
			t.Errorf("route_status=%q: %q, %v; want it accepted", value, got, err)
		}
	}
	_, err := parseRouteStatusFilter("unresponsive")
	if err == nil || !strings.Contains(err.Error(), "holder_unresponsive") {
		t.Fatalf("route_status=unresponsive: %v, want a refusal naming holder_unresponsive", err)
	}
}

// What an issue read says about the session holding its claim. The read's source is this
// roster, so it answers for a holder the roster lists (live or unresponsive) and reads one it
// does not list as gone; takeable_at is the instant another agent may take the claim without a
// person, which is only ever answered for a holder that will come free.
func TestClaimLivenessDatesWhenAnUnresponsiveHoldersClaimComesFree(t *testing.T) {
	t.Parallel()
	const lastSeen = 1700000000000
	served := stateRosterServer(t, []map[string]any{
		{"session_id": "ses-live", "state": "live", "last_seen": lastSeen},
		{"session_id": "ses-stalled", "state": "unresponsive", "last_seen": lastSeen},
	})
	roster := listedRoster(t, served)
	now := time.UnixMilli(lastSeen).Add(7 * time.Minute).UTC()
	claim := func(kind, id string) *model.IssueClaim {
		return &model.IssueClaim{Actor: model.Actor{Kind: kind, ID: id}, At: now}
	}
	text := func(liveness model.IssueClaimLiveness) string {
		part := func(value *time.Time) string {
			if value == nil {
				return "null"
			}
			return value.UTC().Format(time.RFC3339)
		}
		state := "null"
		if liveness.HolderState != nil {
			state = *liveness.HolderState
		}
		return state + " " + part(liveness.LastSeen) + " " + part(liveness.TakeableAt)
	}
	seen := time.UnixMilli(lastSeen).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name  string
		claim *model.IssueClaim
		want  string
	}{
		{name: "a live holder", claim: claim("session", "ses-live"), want: "live " + seen + " null"},
		{name: "an unresponsive holder", claim: claim("session", "ses-stalled"),
			want: "unresponsive " + seen + " " + time.UnixMilli(lastSeen).Add(20*time.Minute).UTC().Format(time.RFC3339)},
		{name: "a holder the registry has no record of", claim: claim("session", "ses-ended"),
			want: "gone null " + now.Format(time.RFC3339)},
		{name: "a human holder", claim: claim("user", "alice@example.com"), want: "null null null"},
		{name: "nobody", claim: nil, want: "null null null"},
	} {
		if got := text(roster.claimLiveness(tc.claim, now)); got != tc.want {
			t.Errorf("%s: holder_state/last_seen/takeable_at = %s, want %s", tc.name, got, tc.want)
		}
	}
	outside := roster
	outside.hides = func(holder model.Actor) bool { return holder.Project != nil && *holder.Project != "PUB" }
	outside.shown = map[string]bool{"ses-live": true}
	placed := func(id, project string) *model.IssueClaim {
		held := claim("session", id)
		held.Actor.Project = &project
		return held
	}
	late := time.UnixMilli(lastSeen).Add(21 * time.Minute).UTC()
	for _, tc := range []struct {
		name  string
		claim *model.IssueClaim
		at    time.Time
		want  string
	}{
		{"a live holder of a hidden project", placed("ses-live", "PRIV"), now, "unknown null null"},
		{"an unresponsive holder of a hidden project", placed("ses-stalled", "PRIV"), now, "unknown null null"},
		{"the same once its claim can be taken", placed("ses-stalled", "PRIV"), late, "unknown null " + late.Format(time.RFC3339)},
		{"an ended holder of a hidden project", placed("ses-ended", "PRIV"), now, "unknown null " + now.Format(time.RFC3339)},
		{"a hidden session whose claim names no project", claim("session", "ses-stalled"), now, "unknown null null"},
		{"a visible holder", placed("ses-live", "PUB"), now, "live " + seen + " null"},
		{"an ended holder whose claim names no project", claim("session", "ses-ended"), now, "gone null " + now.Format(time.RFC3339)},
	} {
		if got := text(outside.claimLiveness(tc.claim, tc.at)); got != tc.want {
			t.Errorf("%s, to a reader outside its project: %s, want %s", tc.name, got, tc.want)
		}
	}
	silent := routeRoster{reason: model.RouteReasonUnreachable}
	if got := text(silent.claimLiveness(claim("session", "ses-live"), now)); got != "unknown null null" {
		t.Fatalf("with no list to judge by: %s, want unknown null null", got)
	}
}

// The route_roster row the release before session states stored carries its sessions with no
// state at all, and every process reads that one row until an answer replaces it. Left at the
// zero state each of those sessions would be nobody: every route to one no_holder and every
// claim it holds gone, so a rolling deploy would report the whole fleet absent. That release
// asked the listener for the live list alone, so a session on its row is one it read live, and
// that is how this one reads it. The empty field is the whole difference: a row this release
// stores names a state on every session it carries - and never gone, which is a session the
// list does not carry at all - so a state it does name is read as it stands.
func TestAStoredRowFromBeforeSessionStatesReadsItsSessionsLive(t *testing.T) {
	t.Parallel()
	const lastSeen = 1700000000000
	stored := []byte(`[
		{"session_id":"ses-old","title":"worker ses-old","roles":["sre"],"last_seen":1700000000000},
		{"session_id":"ses-stalled","title":"worker ses-stalled","roles":["planner"],
		 "last_seen":1700000000000,"state":"unresponsive"}
	]`)
	cache := &rosterCache{}
	roster, err := cache.remember(time.UnixMilli(lastSeen), true, "", "", stored)
	if err != nil {
		t.Fatalf("read the stored answer: %v", err)
	}
	for _, tc := range []struct{ route, want string }{
		{route: "session:ses-old", want: "live ses-old"},
		{route: "role:sre", want: "live ses-old"},
		{route: "session:ses-stalled", want: "holder_unresponsive ses-stalled"},
		{route: "role:planner", want: "holder_unresponsive ses-stalled"},
		{route: "session:ses-ended", want: "no_holder null"},
	} {
		reach := roster.reach(&tc.route)
		if got := reachText(reach.RouteStatus, reach.RouteHolder); got != tc.want {
			t.Errorf("%s reaches %s, want %s", tc.route, got, tc.want)
		}
	}
	now := time.UnixMilli(lastSeen).Add(time.Minute).UTC()
	claim := &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "ses-old"}, At: now}
	liveness := roster.claimLiveness(claim, now)
	if liveness.HolderState == nil || *liveness.HolderState != envoy.StateLive {
		t.Fatalf("holder_state = %v, want live", liveness.HolderState)
	}
	if liveness.TakeableAt != nil {
		t.Fatalf("takeable_at = %v, want null for a live holder", liveness.TakeableAt)
	}
}

// A route is judged against the stored listener answer, the route_roster row. When the database
// cannot read that row, the failure is the database's: a filter for a judged state answers it as
// one, never as the listener's silence (503 ENVOY_UNAVAILABLE, whose remedy - route_status=unknown
// - points an operator at the listener). A read that only shows a route still serves the issue,
// with its route unknown.
func TestARouteStatusFilterAnswersAFailedRosterReadAsTheDatabases(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, database := routeStatusServer(t, roster)
	key := routedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "live", "ses-sre", "")

	if _, err := database.Pool.Exec(context.Background(), `alter table route_roster rename to route_roster_unreadable`); err != nil {
		t.Fatalf("make the route_roster row unreadable: %v", err)
	}
	for _, filter := range []string{"live", "no_holder"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status="+filter, nil, "alice")
		code := decodeBody[struct {
			Code string `json:"code"`
		}](t, response).Code
		if response.Code != http.StatusInternalServerError || code == "ENVOY_UNAVAILABLE" {
			t.Fatalf("route_status=%s with the roster unreadable: status=%d body=%s, want 500 naming no listener failure",
				filter, response.Code, response.Body.String())
		}
	}
	requireReach(t, handler, key, "unknown", "", "unreachable")
}

func secondRouteStatusServer(t *testing.T, served *server) (http.Handler, *server) {
	t.Helper()
	deps := served.deps
	deps.System = storetest.SecondProcess(t, served.deps.System)
	deps.Store = storetest.RequestAsReleased(t, deps.System)
	deps.Notices = nil
	mux := http.NewServeMux()
	other := register(mux, served.lifetime, deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, other) })
	other.rosters.ttl, other.rosters.silenceTTL = served.rosters.ttl, served.rosters.silenceTTL
	other.rosters.timeout = served.rosters.timeout
	return mux, other
}

// Two server processes judge a route against one listener answer: the one the first stored
// serves the second for its TTL, so a route the first reads live is never read as reaching nobody
// on the second because the second asked the listener a moment later, and the second makes no
// call of its own. The answered TTL is past the run (pastTheRun), so a slow machine's reads stay
// inside it.
func TestTwoServersJudgeARouteAgainstTheOneStoredListenerAnswer(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, _, served := cachedRouteStatusServer(t, roster)
	served.rosters.ttl = pastTheRun
	other, _ := secondRouteStatusServer(t, served)
	key := routedIssueKey(t, handler, "role:sre")
	before := roster.lookups.Load()

	if got := detailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("the first server reads %s, want live ses-sre", got)
	}
	roster.end("ses-sre")
	if got := detailReach(t, other, key); got != "live ses-sre" {
		t.Fatalf("the second server reads %s inside the TTL of the answer the first stored, want live ses-sre", got)
	}
	if got := detailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("the first server reads %s on its second read, want live ses-sre", got)
	}
	if calls := roster.lookups.Load() - before; calls != 1 {
		t.Fatalf("three reads on two servers inside the TTL made %d listener calls, want 1", calls)
	}
}

// A listener failure one server meets is every server's: the stored silence has the second read
// unknown too, without a call of its own, even though the listener answers again by then. Both
// TTLs are past the run (pastTheRun), so a slow machine's reads stay inside the silence.
func TestAListenerFailureOneServerMetReadsUnknownOnTheOther(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.down.Store(true)
	handler, _, served := cachedRouteStatusServer(t, roster)
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
	other, _ := secondRouteStatusServer(t, served)
	key := routedIssueKey(t, handler, "role:sre")
	before := roster.lookups.Load()

	if got := detailReach(t, handler, key); got != "unknown null" {
		t.Fatalf("the first server reads %s with the listener down, want unknown null", got)
	}
	roster.down.Store(false)
	roster.set("ses-sre", "sre")
	if got := detailReach(t, other, key); got != "unknown null" {
		t.Fatalf("the second server reads %s inside the silence the first stored, want unknown null", got)
	}
	blind := dispatchRequest(t, other, http.MethodGet, "/api/v1/issues?project=TEST&route_status=no_holder", nil, "alice")
	if blind.Code != http.StatusServiceUnavailable {
		t.Fatalf("route_status=no_holder on the second server inside the silence: status=%d body=%s, want 503", blind.Code, blind.Body.String())
	}
	if calls := roster.lookups.Load() - before; calls != 1 {
		t.Fatalf("three reads on two servers inside the silence made %d listener calls, want 1", calls)
	}
}

// A refill one server met is a refill on every server. dispatch://INFRA-261's approved spec
// (version 14) has every Dispatch view that reads the agent list - the Agents page and route
// status among them - show a refilling state while the listener refills, and never an agent's
// absence or an unreachable listener. The second server reads the answer the first stored, so it
// must show that same refilling state: route status unknown for the refilling reason, and the
// Agents read the ENVOY_REFILLING answer with the listener's own Retry-After. Both TTLs are past
// the run (pastTheRun), so a slow machine's reads stay inside them.
func TestARefillOneServerMetIsARefillOnTheOther(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	roster.refilling.Store(true)
	handler, _, served := cachedRouteStatusServer(t, roster)
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
	other, _ := secondRouteStatusServer(t, served)
	key := routedIssueKey(t, handler, "role:sre")

	requireReach(t, handler, key, "unknown", "", "refilling")
	requireReach(t, other, key, "unknown", "", "refilling")
	requireEnvoyRefilling(t, dispatchRequest(t, other, http.MethodGet, "/api/v1/agents", nil, "alice"), "7")
}

// A listener answer is stored only over an older one, by when its call was sent: a fetch that was
// sent first and answers last does not replace the answer a later fetch on the other server
// stored, and the reads waiting on it are served that newer answer. The listener holds its first
// call and answers it with nobody; every later call lists ses-sre holding sre. Both servers run
// on a clock that stands still (clocktest.Held), so neither the listener client's window nor the
// fetch's bound ends the first fetch while the test holds it, and an answer serves past the run
// (pastTheRun), so the reads below stay inside the newer one however slow the machine.
func TestAnOlderListenerAnswerNeverReplacesANewerOne(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	gate := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			<-gate
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
	}))
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	testcleanup.Add(t, listener.Close)
	testcleanup.Add(t, release)
	_, _, _, first := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	first.rosters.ttl = pastTheRun
	_, second := secondRouteStatusServer(t, first)

	older := startRosterRead(first)
	awaitCalls(t, &calls, 1)
	if got := sreReach(readRoster(t, second, context.Background())); got != "live ses-sre" {
		t.Fatalf("the second server's own fetch reads %s, want live ses-sre", got)
	}
	release()
	if got := sreReach(receiveRoster(t, "the read waiting on the older fetch to return", older)); got != "live ses-sre" {
		t.Fatalf("the read waiting on the older fetch reads %s, want the newer stored live ses-sre", got)
	}
	if got := sreReach(readRoster(t, first, context.Background())); got != "live ses-sre" {
		t.Fatalf("the first server's next read reads %s, want the newer stored live ses-sre", got)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("the listener saw %d calls, want 2: one fetch per server", got)
	}
}

const (
	hiddenHolderLiveRole       = "role:alpha"
	hiddenHolderStalledRole    = "role:gamma"
	hiddenHolderSeenRole       = "role:beta"
	hiddenHolderVacantRole     = "role:nobody"
	hiddenHolderLiveSession    = "session:" + plannerSessionID
	hiddenHolderStalledSession = "session:" + interruptTestSession
)

type hiddenRouteRig struct {
	handler    http.Handler
	database   *store.Store
	served     *server
	statements *statementCounter
	issues     map[string]string
	asks       map[string]string
	restrict   func()
}

func newHiddenRouteRig(t *testing.T) *hiddenRouteRig {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"session_id": plannerSessionID, "state": "live", "last_seen": 1700000000000, "roles": []string{"alpha"}},
			{"session_id": interruptTestSession, "state": "unresponsive", "last_seen": 1699999000000, "roles": []string{"gamma"}},
			{"session_id": reviewerSessionID, "state": "live", "last_seen": 1700000000000, "roles": []string{"beta"}},
		})
	}))
	testcleanup.Add(t, listener.Close)
	rig := &hiddenRouteRig{statements: &statementCounter{}, issues: map[string]string{}, asks: map[string]string{}}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(), tracer: rig.statements,
	})
	served.rosters.ttl = pastTheRun
	rig.handler, rig.database, rig.served = handler, database, served
	createPlainIssue(t, handler, "VAULT")
	createPlainIssue(t, handler, "OPEN")
	for _, route := range []string{hiddenHolderLiveRole, hiddenHolderStalledRole, hiddenHolderSeenRole, hiddenHolderVacantRole, hiddenHolderLiveSession, hiddenHolderStalledSession} {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "OPEN", "title": "Routed work", "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue for %s: %d %s", route, created.Code, created.Body)
		}
		key := decodeBody[routedIssue](t, created).Key
		rig.issues[route], rig.asks[route] = key, openAskAs(t, handler, key, "session-asker", "Which way?")
		if routed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"route": route}, "alice"); routed.Code != http.StatusOK {
			t.Fatalf("route %s to %s: %d %s", key, route, routed.Code, routed.Body)
		}
	}
	for _, use := range []store.SessionUse{
		{Session: plannerSessionID, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true},
		{Session: interruptTestSession, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true},
		{Session: reviewerSessionID, Person: "alice", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true},
	} {
		if settled, err := store.RecordSessionUse(t.Context(), database.Pool, use); err != nil || !settled {
			t.Fatalf("record the use of %s: settled=%t error=%v", use.Session, settled, err)
		}
	}
	rig.restrict = func() {
		t.Helper()
		makeMessageProjectPrivate(t, deps)
		seedMember(t, database, deps, "carol@example.com", "full", "")
		seedMember(t, database, deps, "bob@example.com", "restricted", "OPEN")
	}
	return rig
}

func (rig *hiddenRouteRig) visibilityReads(since int) int {
	rig.statements.mu.Lock()
	defer rig.statements.mu.Unlock()
	reads := 0
	for _, statement := range rig.statements.sent[since:] {
		if strings.Contains(statement.sql, access.RosterSessionsSQL) {
			reads++
		}
	}
	return reads
}

func routeReaches(t *testing.T, body []byte) map[string]string {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	reaches := map[string]string{}
	var visit func(any)
	visit = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				visit(item)
			}
		case map[string]any:
			reach := value
			if nested, held := value["reach"].(map[string]any); held {
				reach = nested
			}
			route, routed := value["route"].(string)
			status, judged := reach["route_status"].(string)
			if routed && judged {
				var holder *string
				if named, held := reach["route_holder"].(string); held {
					holder = &named
				}
				reaches[route] = reachText(&status, holder)
			}
			for _, member := range value {
				visit(member)
			}
		}
	}
	visit(answer)
	return reaches
}

func TestARouteHeldByAHiddenSessionReachesNobody(t *testing.T) {
	t.Parallel()
	rig := newHiddenRouteRig(t)
	const nobody = "no_holder null"
	held := map[string]string{
		hiddenHolderLiveRole:       "live " + plannerSessionID,
		hiddenHolderLiveSession:    "live " + plannerSessionID,
		hiddenHolderStalledRole:    "holder_unresponsive " + interruptTestSession,
		hiddenHolderStalledSession: "holder_unresponsive " + interruptTestSession,
		hiddenHolderSeenRole:       "live " + reviewerSessionID,
		hiddenHolderVacantRole:     nobody,
	}
	hidden := map[string]string{
		hiddenHolderLiveRole:       nobody,
		hiddenHolderLiveSession:    nobody,
		hiddenHolderStalledRole:    nobody,
		hiddenHolderStalledSession: nobody,
		hiddenHolderSeenRole:       "live " + reviewerSessionID,
		hiddenHolderVacantRole:     nobody,
	}
	lists := []string{"/api/v1/issues?project=OPEN", "/api/v2/issues?project=OPEN"}
	inboxes := []string{"/api/v1/inbox", "/api/v2/me/inbox?waiting_on=anyone", "/api/v2/asks?include=thread"}
	check := func(t *testing.T, login string, want map[string]string, targets []string, statements int) {
		t.Helper()
		read := func(target string) *httptest.ResponseRecorder {
			t.Helper()
			since := rig.statements.mark()
			response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s reads %s: %d %s", login, target, response.Code, response.Body)
			}
			if got := rig.visibilityReads(since); got != statements {
				t.Errorf("%s's read of %s sent %d statements for the sessions they see, want %d", login, target, got, statements)
			}
			return response
		}
		for route, reach := range want {
			for _, target := range []string{
				"/api/v1/issues/" + rig.issues[route], "/api/v2/issues/" + rig.issues[route] + "?include=reach", "/api/v1/asks/" + rig.asks[route],
			} {
				response := read(target)
				if got := routeReaches(t, response.Body.Bytes())[route]; got != reach {
					t.Errorf("%s reads %s reaching %q on %s, want %q", login, route, got, target, reach)
				}
				if reach == nobody && strings.HasPrefix(route, "role:") &&
					(strings.Contains(response.Body.String(), plannerSessionID) || strings.Contains(response.Body.String(), interruptTestSession)) {
					t.Errorf("%s's read of %s names the hidden holder: %s", login, target, response.Body)
				}
			}
		}
		for _, target := range targets {
			got := routeReaches(t, read(target).Body.Bytes())
			for route, reach := range want {
				if got[route] != reach {
					t.Errorf("%s reads %s reaching %q on %s, want %q", login, route, got[route], target, reach)
				}
			}
		}
	}
	everyList := slices.Concat(lists, inboxes)
	check(t, "alice", held, everyList, 0)
	rig.restrict()
	t.Run("a reader who sees the holders", func(t *testing.T) { check(t, "alice", held, everyList, 1) })
	t.Run("a full member outside their project", func(t *testing.T) { check(t, "carol@example.com", hidden, everyList, 1) })
	t.Run("a limited member", func(t *testing.T) { check(t, "bob@example.com", hidden, inboxes, 1) })

	since := rig.statements.mark()
	agents := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, "carol@example.com")
	if agents.Code != http.StatusOK || !strings.Contains(agents.Body.String(), reviewerSessionID) {
		t.Fatalf("the agent list for carol: %d %s, want the session of OPEN", agents.Code, agents.Body)
	}
	if got := rig.visibilityReads(since); got != 1 {
		t.Errorf("the agent list sent %d statements for the sessions its reader sees, want its own one", got)
	}
}

func TestARouteStatusFilterJudgesAHiddenHolderAsNobody(t *testing.T) {
	t.Parallel()
	rig := newHiddenRouteRig(t)
	rig.restrict()
	for login, want := range map[string]map[string][]string{
		"alice": {
			"live":                {hiddenHolderLiveRole, hiddenHolderLiveSession, hiddenHolderSeenRole},
			"holder_unresponsive": {hiddenHolderStalledRole, hiddenHolderStalledSession},
			"no_holder":           {hiddenHolderVacantRole},
		},
		"carol@example.com": {
			"live":                {hiddenHolderSeenRole},
			"holder_unresponsive": {},
			"no_holder":           {hiddenHolderLiveRole, hiddenHolderLiveSession, hiddenHolderStalledRole, hiddenHolderStalledSession, hiddenHolderVacantRole},
		},
	} {
		for status, routes := range want {
			keys := make([]string, len(routes))
			for index, route := range routes {
				keys[index] = rig.issues[route]
			}
			slices.Sort(keys)
			for _, target := range []string{
				"/api/v1/issues?project=OPEN&route_status=" + status,
				"/api/v1/issues?project=OPEN&order=rank&limit=20&route_status=" + status,
				"/api/v2/issues?project=OPEN&sort=rank&limit=20&route_status=" + status,
			} {
				rows, total := crossRankListed(t, dispatchRequest(t, rig.handler, http.MethodGet, target, nil, login))
				got := crossRankRowKeys(rows)
				slices.Sort(got)
				if !slices.Equal(got, keys) || total != len(keys) {
					t.Errorf("%s reads %s as %v of %d, want %v", login, target, got, total, keys)
				}
			}
		}
	}

	seedExec(t, rig.database, "make the sessions a reader sees unreadable",
		`alter function public.session_clause_visible(text, jsonb, boolean) rename to session_clause_unreadable`)
	for _, status := range []string{"live", "no_holder"} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues?project=OPEN&route_status="+status, nil, "carol@example.com")
		if code, _ := refusalOf(t, response); response.Code != http.StatusInternalServerError || code == "ENVOY_UNAVAILABLE" {
			t.Errorf("route_status=%s with the sessions unreadable: %d %s, want 500 naming no listener failure", status, response.Code, response.Body)
		}
	}
	for _, route := range []string{hiddenHolderLiveRole, hiddenHolderSeenRole, hiddenHolderVacantRole} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issues[route], nil, "carol@example.com")
		if response.Code != http.StatusOK {
			t.Fatalf("read the issue of %s with the sessions unreadable: %d %s", route, response.Code, response.Body)
		}
		if got := routeReaches(t, response.Body.Bytes())[route]; got != "unknown null" {
			t.Errorf("%s reaches %q with the sessions unreadable, want unknown null", route, got)
		}
	}
}

func TestARouteRosterResolvesAnUnreadRequestViewer(t *testing.T) {
	t.Parallel()
	rig := newHiddenRouteRig(t)
	rig.restrict()
	rig.served.deps.ListenerRosterUncached = true
	reach := func(ctx context.Context) string {
		t.Helper()
		roster, err := rig.served.readRouteRoster(ctx)
		if err != nil {
			t.Fatalf("read the route roster: %v", err)
		}
		route := hiddenHolderLiveSession
		got := roster.reach(&route)
		return reachText(got.RouteStatus, got.RouteHolder)
	}
	unread := func(login string) context.Context {
		return rig.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(login)))
	}

	if got := reach(t.Context()); got != "live "+plannerSessionID {
		t.Errorf("a read with no request viewer reaches %q, want the live holder", got)
	}
	if got := reach(unread("alice")); got != "live "+plannerSessionID {
		t.Errorf("an unread viewer that sees the holder reaches %q, want the live holder", got)
	}
	outside := unread("carol@example.com")
	if got := reach(outside); got != "no_holder null" {
		t.Errorf("an unread viewer that does not see the holder reaches %q, want no_holder null", got)
	}
	viewer, err := rig.served.requestViewer(outside)
	if err != nil {
		t.Fatalf("read the outsider's viewer: %v", err)
	}
	holdListedProject(outside, viewer, "VAULT")
	if got := reach(outside); got != "live "+plannerSessionID {
		t.Errorf("a write held to the holder's project reaches %q, want the live holder", got)
	}
	unresolved := withRequestViewer(t.Context(), model.Actor{Kind: "user", ID: "carol@example.com"})
	if roster, err := rig.served.readRouteRoster(unresolved); err == nil {
		t.Errorf("a roster whose viewer cannot be resolved listed %d sessions, want an error", len(roster.sessions))
	}
}
