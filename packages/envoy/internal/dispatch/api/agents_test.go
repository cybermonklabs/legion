package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func agentsHandler(t *testing.T, envoyURL string) http.Handler {
	t.Helper()
	return agentsHandlerWithStore(t, envoyURL, storetest.Open(t))
}

func agentsHandlerWithStore(t *testing.T, envoyURL string, database *store.Store) http.Handler {
	t.Helper()
	deps := Deps{
		Store:       database,
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		Envoy:       envoy.New(envoyURL),
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	t.Cleanup(func() { waitBackgroundOf(t, served) })
	return mux
}

func TestAgentsListsLiveSessionsNewestFirstForHumans(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"older","title":"worker","last_seen":100,"port":1,"topics":["t"]},{"session_id":"b","title":"planner","last_seen":200},{"session_id":"a","title":"reviewer","last_seen":200}]`))
	}))
	defer listener.Close()

	response := dispatchRequest(t, agentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	if got := []any{rows[0]["session_id"], rows[1]["session_id"], rows[2]["session_id"]}; !reflect.DeepEqual(got, []any{"a", "b", "older"}) {
		t.Fatalf("order = %v", got)
	}
	if _, leaked := rows[2]["port"]; leaked {
		t.Fatal("port must not be exposed")
	}
	if _, leaked := rows[2]["topics"]; leaked {
		t.Fatal("topics must not be exposed")
	}
	if rows[0]["capabilities"] == nil || rows[0]["roles"] == nil {
		t.Fatalf("missing slices must encode as []: %v", rows[0])
	}
}

// GET /api/v1/agents carries each session's real machine (host) wherever the listener reported
// it, and keeps machine_id (the listener that owns the session's delivery) untouched beside it.
func TestAgentsReportsHostFromListener(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"a","title":"planner","machine_id":"example-listener","host":"example-host-a","last_seen":100}]`))
	}))
	defer listener.Close()

	response := dispatchRequest(t, agentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	if rows[0]["machine_id"] != "example-listener" {
		t.Fatalf("machine_id = %v, want the routing listener's own machine unchanged", rows[0]["machine_id"])
	}
	if rows[0]["host"] != "example-host-a" {
		t.Fatalf("host = %v, want the listener-reported host", rows[0]["host"])
	}
}

// A listener that predates the "host" field answers with none; Dispatch must still show a
// machine rather than an empty one during a partial rollout.
func TestAgentsFallsBackToMachineIDWhenListenerReportsNoHost(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"a","title":"planner","machine_id":"example-listener","last_seen":100}]`))
	}))
	defer listener.Close()

	response := dispatchRequest(t, agentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	if rows[0]["host"] != "example-listener" {
		t.Fatalf("host = %v, want the machine_id fallback", rows[0]["host"])
	}
}

// tmuxPlaceWire is the ten-member place object, written once on this side of the wire. The same
// literal is parsed through the Agent contract in packages/contracts/src/dispatch-api.test.ts
// ("carries a session's whole tmux place"), so the two sides can only agree on these names: a
// member renamed, added or dropped in Go alone fails the key-set assertion below, and one
// renamed in TypeScript alone fails that file's typecheck. Keep the two literals identical.
const tmuxPlaceWire = `{` +
	`"socket":"/tmp/tmux-1000/default",` +
	`"server_pid":"4242",` +
	`"session_name":"legion",` +
	`"window_id":"@7",` +
	`"window_index":3,` +
	`"window_name":"infra-883",` +
	`"pane_id":"%12",` +
	`"pane_index":1,` +
	`"layout":"a1b2,180x44,0,0,7",` +
	`"zoomed":true` +
	`}`

// GET /api/v1/agents carries a session's tmux place from the listener untouched, member for
// member and name for name: the pages that draw a machine's panes read these names and nothing
// else, so a key answered under another name draws nothing and raises no error anywhere.
func TestAgentsTmuxPlaceIsAnsweredMemberForMember(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"a","title":"planner","machine_id":"example-listener","last_seen":100,"tmux_place":` + tmuxPlaceWire + `}]`))
	}))
	defer listener.Close()

	response := dispatchRequest(t, agentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	answered, named := rows[0]["tmux_place"].(map[string]any)
	if !named {
		t.Fatalf("row = %v, want a tmux_place object", rows[0])
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(tmuxPlaceWire), &sent); err != nil {
		t.Fatalf("decode the place the listener sent: %v", err)
	}
	if !reflect.DeepEqual(answered, sent) {
		t.Fatalf("tmux_place = %v, want the listener's place unchanged: %v", answered, sent)
	}
}

// A session in no pane - one in Kubernetes, or any process started outside tmux - must be
// answered with no tmux_place key at all, so a cluster that runs no tmux pays no bytes per row
// and a reader never takes an empty place for a pane.
func TestAgentsTmuxPlaceIsAbsentForASessionOutsideTmux(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"a","title":"planner","machine_id":"example-listener","host":"example-host-a","last_seen":100}]`))
	}))
	defer listener.Close()

	response := dispatchRequest(t, agentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	if _, named := rows[0]["tmux_place"]; named {
		t.Fatalf("row = %v, want no tmux_place key for a session outside tmux", rows[0])
	}
}

// A listener that predates the field names no place for any session, and its rows must be
// answered exactly as they are today: no tmux_place key, and every other field untouched.
func TestAgentsTmuxPlaceFromAListenerThatPredatesTheFieldChangesNothing(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"a","title":"planner","dir":"/w/planner","machine_id":"example-listener","roles":["planner"],"capabilities":["btw"],"last_seen":100,"state":"live"}]`))
	}))
	defer listener.Close()

	response := dispatchRequest(t, agentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	want := map[string]any{
		"session_id":    "a",
		"title":         "planner",
		"dir":           "/w/planner",
		"machine_id":    "example-listener",
		"host":          "example-listener",
		"roles":         []any{"planner"},
		"capabilities":  []any{"btw"},
		"last_seen":     float64(100),
		"state":         "live",
		"open_asks":     float64(0),
		"last_activity": nil,
	}
	if !reflect.DeepEqual(rows[0], want) {
		t.Fatalf("row = %v, want the answer this release already gives: %v", rows[0], want)
	}
}

func TestAgentsIncludeGroupedOpenAskCountsAndLastActivity(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[
			{"session_id":"planner","title":"Planner","dir":"/w/planner","machine_id":"host-a","roles":["planner"],"capabilities":["btw"],"last_seen":200},
			{"session_id":"reviewer","title":"Reviewer","dir":"/w/reviewer","machine_id":"host-b","roles":[],"capabilities":[],"last_seen":100}
		]`))
	}))
	defer listener.Close()

	database := storetest.Open(t)
	ctx := context.Background()
	// TEST-2's open ask on a closed issue is what a close by a release older than the withdrawal
	// leaves during a roll, until the repair withdraws it: the counts still leave it out.
	for _, query := range []string{
		`insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values ('TEST-1', 'TEST', 1, 'Test issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, closed_at) values ('TEST-2', 'TEST', 2, 'Closed issue', 'done', '{"kind":"user","id":"alice"}', 'V', '2026-09-13T11:00:00Z')`,
		`insert into asks (issue_key, author, question, state) values
			('TEST-1', '{"kind":"session","id":"planner"}', 'First open question', 'open'),
			('TEST-1', '{"kind":"session","id":"planner"}', 'Second open question', 'open'),
			('TEST-2', '{"kind":"session","id":"planner"}', 'Closed issue question', 'open')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('TEST-1', 1, 'message.created', '{"kind":"session","id":"planner"}', '{}', false, '2026-09-13T12:00:00Z'),
			('TEST-1', 2, 'message.created', '{"kind":"session","id":"planner"}', '{}', false, '2026-09-13T13:00:00Z')`,
	} {
		if _, err := database.Pool.Exec(ctx, query); err != nil {
			t.Fatalf("seed agent enrichment data: %v", err)
		}
	}

	response := dispatchRequest(
		t,
		agentsHandlerWithStore(t, listener.URL, database),
		http.MethodGet,
		"/api/v1/agents",
		nil,
		"alice",
	)
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]struct {
		SessionID    string  `json:"session_id"`
		OpenAsks     int     `json:"open_asks"`
		LastActivity *string `json:"last_activity"`
	}](t, response)
	if len(rows) != 2 {
		t.Fatalf("rows = %#v, want two live sessions", rows)
	}
	if rows[0].SessionID != "planner" || rows[0].OpenAsks != 2 {
		t.Fatalf("planner row = %#v, want two open asks from the open issue", rows[0])
	}
	if rows[0].LastActivity == nil || *rows[0].LastActivity != "2026-09-13T13:00:00Z" {
		t.Fatalf("planner activity = %#v, want newest session event", rows[0].LastActivity)
	}
	if rows[1].SessionID != "reviewer" || rows[1].OpenAsks != 0 || rows[1].LastActivity != nil {
		t.Fatalf("reviewer row = %#v, want no open asks or activity", rows[1])
	}
}

// A bearer session needs to see who advertises which delivery modes before it targets a
// message; the issue-less POST /agents/{session}/messages needs the person scope, which the
// deployment's shared token does not hold.
func TestAgentsListsCapabilitiesForBearerCallers(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","last_seen":100,"capabilities":["aside","btw"]}]`))
	}))
	defer listener.Close()
	handler := agentsHandler(t, listener.URL)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	if len(rows) != 1 || !reflect.DeepEqual(rows[0]["capabilities"], []any{"aside", "btw"}) {
		t.Fatalf("rows = %v", rows)
	}

	response = bearerRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{
		"body": "hi", "delivery": "btw",
		"actor": map[string]string{"kind": "session", "id": "s2"},
	})
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("issue-less targeted message by the shared token: status %d: %s, want 403 %s", response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
}

func TestAgentsReportsListenerUnavailable(t *testing.T) {
	t.Parallel()
	for name, envoyURL := range map[string]func(t *testing.T) string{
		// A port the subtest holds and nothing listens on, so every dial to it is refused and no
		// other program can answer it (testport.Refused).
		"refused":      func(t *testing.T) string { return "http://" + testport.Refused(t) },
		"unconfigured": func(*testing.T) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := dispatchRequest(t, agentsHandler(t, envoyURL(t)), http.MethodGet, "/api/v1/agents", nil, "alice")
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
				t.Fatalf("status %d: %s", response.Code, response.Body.String())
			}
		})
	}
}

// A listener URL holding a made-up token as its user name, with nothing listening: the agents
// list answers 503 ENVOY_UNAVAILABLE carrying the fetch's error, and that answer, which any API
// caller reads, holds no part of the token, though net/http's error quotes the request URL with
// only a password masked. Boot refuses such an ENVOY_URL; the answer names none of it all the same.
func TestAgentsListenerUnavailableAnswerHoldsNoTokenOfTheListenersURL(t *testing.T) {
	t.Parallel()
	const token = "madeUpEnvoyToken0123"
	envoyURL := "http://" + token + "@" + testport.Refused(t)
	response := dispatchRequest(t, agentsHandler(t, envoyURL), http.MethodGet, "/api/v1/agents", nil, "alice")
	body := response.Body.String()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("status %d: %s, want 503 ENVOY_UNAVAILABLE", response.Code, body)
	}
	if strings.Contains(body, token[:10]) {
		t.Errorf("the 503 answer %s holds part of the token", body)
	}
}

// agentIDs reads GET /api/v1/agents and answers the session ids it lists, in its order.
func agentIDs(t *testing.T, handler http.Handler) []string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list agents: status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]struct {
		SessionID string `json:"session_id"`
	}](t, response)
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.SessionID
	}
	return ids
}

// sessionsListener is a listener whose GET /v1/sessions answers the JSON list answer. calls counts
// the requests that reached it.
func sessionsListener(t *testing.T, answer string) (url string, calls *atomic.Int32) {
	t.Helper()
	calls = &atomic.Int32{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(listener.Close)
	return listener.URL, calls
}

// The agents list and issue reads share the process's one copy of the listener's sessions: an
// agents list, an issue read and a second agents list inside the TTL make one listener call, and
// the second list is the first answer even though the listener's own answer has changed since.
func TestAgentsListsAndIssueReadsWithinTheTTLShareOneListenerCall(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, _, served := cachedRouteStatusServer(t, roster)
	// pastTheRun, not the deployment's five seconds, so the window never closes during the run
	// however slow the machine's reads are.
	served.rosters.ttl = pastTheRun
	key := routedIssueKey(t, handler, "role:sre")
	before := roster.lookups.Load()

	if got := agentIDs(t, handler); !reflect.DeepEqual(got, []string{"ses-sre"}) {
		t.Fatalf("first agents list = %v, want [ses-sre]", got)
	}
	if got := detailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("issue read after the agents list: %s, want live ses-sre", got)
	}
	roster.end("ses-sre")
	roster.set("ses-new", "sre")
	if got := agentIDs(t, handler); !reflect.DeepEqual(got, []string{"ses-sre"}) {
		t.Fatalf("second agents list inside the TTL = %v, want the cached [ses-sre]", got)
	}
	if calls := roster.lookups.Load() - before; calls != 1 {
		t.Fatalf("two agents lists and an issue read inside the TTL made %d listener calls, want 1", calls)
	}
}

// A listener that fails answers every agents list 503 ENVOY_UNAVAILABLE with the fetch's own
// error, and is asked once within the silence window: the second list answers the kept failure
// without asking again. A list after the window asking the listener again is the cache's own
// rule (issue_route_status_cache_test.go). The window is pastTheRun, so it never closes during the
// run however slow the machine's second list is.
func TestAgentsAnswer503ThroughTheSilenceWindow(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.down.Store(true)
	handler, _, served := cachedRouteStatusServer(t, roster)
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
	before := roster.lookups.Load()

	for read := 1; read <= 2; read++ {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		body := response.Body.String()
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"ENVOY_UNAVAILABLE"`) ||
			!strings.Contains(body, "GET /v1/sessions returned 503") {
			t.Fatalf("agents list %d with the listener down: status %d: %s, want 503 ENVOY_UNAVAILABLE carrying the fetch's error", read, response.Code, body)
		}
	}
	if calls := roster.lookups.Load() - before; calls != 1 {
		t.Fatalf("two agents lists inside the silence window made %d listener calls, want 1", calls)
	}
}

// Every read the cache serves shares one session list, so agents lists and issue reads running
// together leave it as the listener sent it: no list sorts it or fills in a host in place (the
// race detector catches the write itself), and each list still comes out newest first with the
// machine_id standing in for a missing host. The listener sends the sessions oldest first, so the
// sorted order is the reverse of the cached one.
func TestConcurrentAgentsListsAndIssueReadsLeaveTheSharedListAsTheListenerSentIt(t *testing.T) {
	t.Parallel()
	listenerURL, calls := sessionsListener(t, `[
		{"session_id":"a","title":"oldest","machine_id":"box-a","roles":["sre"],"last_seen":100},
		{"session_id":"b","title":"middle","machine_id":"box-b","host":"host-b","last_seen":200},
		{"session_id":"c","title":"newest","machine_id":"box-c","last_seen":300}
	]`)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL})
	// pastTheRun, so the stored answer serves every read of the run however slow the machine is.
	served.rosters.ttl = pastTheRun
	key := routedIssueKey(t, handler, "role:sre")

	const readers = 8
	agents := make([]*httptest.ResponseRecorder, readers)
	issues := make([]*httptest.ResponseRecorder, readers)
	start := make(chan struct{})
	var done sync.WaitGroup
	for index := range readers {
		done.Add(2)
		go func() {
			defer done.Done()
			<-start
			agents[index] = dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		}()
		go func() {
			defer done.Done()
			<-start
			issues[index] = dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		}()
	}
	close(start)
	testwait.Returns(t, "the concurrent agents lists and issue reads to return", done.Wait)

	type agentRow struct {
		SessionID string `json:"session_id"`
		Host      string `json:"host"`
	}
	want := []agentRow{{"c", "box-c"}, {"b", "host-b"}, {"a", "box-a"}}
	for index, response := range agents {
		if response.Code != http.StatusOK {
			t.Fatalf("agents list %d: status %d: %s", index, response.Code, response.Body.String())
		}
		if got := decodeBody[[]agentRow](t, response); !reflect.DeepEqual(got, want) {
			t.Fatalf("agents list %d = %v, want %v", index, got, want)
		}
	}
	for index, response := range issues {
		if response.Code != http.StatusOK {
			t.Fatalf("issue read %d: status %d: %s", index, response.Code, response.Body.String())
		}
		issue := decodeBody[routedIssue](t, response)
		if got := reachText(issue.RouteStatus, issue.RouteHolder); got != "live a" {
			t.Fatalf("issue read %d: %s, want live a", index, got)
		}
	}

	served.rosters.mu.Lock()
	cached := served.rosters.built.sessions
	served.rosters.mu.Unlock()
	sent := make([]agentRow, len(cached))
	for index, session := range cached {
		sent[index] = agentRow{session.SessionID, session.Host}
	}
	if wantSent := []agentRow{{"a", ""}, {"b", "host-b"}, {"c", ""}}; !reflect.DeepEqual(sent, wantSent) {
		t.Fatalf("the cached session list is %v after the reads, want the listener's own %v", sent, wantSent)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("%d agents lists and %d issue reads inside the TTL made %d listener calls, want 1", readers, readers, got)
	}
}

// An agents list whose request ends while it waits on the shared fetch answers 503
// ENVOY_UNAVAILABLE at once, saying why; the fetch runs on, and the next list is its answer.
func TestAnAgentsListWhoseRequestEndsWhileItWaitsOnTheFetchAnswers503(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mux := http.NewServeMux()
	_, calls, release := heldRosterMux(t, mux, Deps{Store: database, Identity: headerIdentity(database)})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil).WithContext(ctx)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		mux.ServeHTTP(response, request)
	}()
	awaitCalls(t, calls, 1)
	cancel()
	// The fetch is held until the release below, so a list that waited on it would never answer.
	testwait.Receive(t, "the agents list to answer once its request ended", answered)
	body := response.Body.String()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"ENVOY_UNAVAILABLE"`) ||
		!strings.Contains(body, "context canceled") {
		t.Fatalf("an agents list whose request ended: status %d: %s, want 503 ENVOY_UNAVAILABLE saying the request ended", response.Code, body)
	}

	release()
	if got := agentIDs(t, mux); !reflect.DeepEqual(got, []string{"ses-sre"}) {
		t.Fatalf("the next agents list = %v, want the fetch's answer [ses-sre]", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("two agents lists made %d listener calls, want 1", got)
	}
}

// While the process drains after a shutdown, the shared fetch, which runs on the process's
// lifetime, cannot answer; an agents list the drain still serves asks a healthy listener on its
// own request and lists its sessions, whether the cache was cold or already holds the shutdown's
// failure.
func TestAnAgentsListDuringAShutdownDrainListsAHealthyListenersSessions(t *testing.T) {
	t.Parallel()
	listenerURL, _ := sessionsListener(t, `[{"session_id":"ses-live","title":"worker","last_seen":100}]`)
	database := storetest.Open(t)
	mux := http.NewServeMux()
	// The process's lifetime has already ended: the server is draining after a shutdown.
	lifetime, shutdown := context.WithCancel(context.Background())
	shutdown()
	register(mux, lifetime, Deps{Store: database, Identity: headerIdentity(database), Envoy: envoy.New(listenerURL)})

	for read := 1; read <= 2; read++ {
		if got := agentIDs(t, mux); !reflect.DeepEqual(got, []string{"ses-live"}) {
			t.Fatalf("agents list %d during the drain = %v, want the listener's [ses-live]", read, got)
		}
	}
}

// answerListRefilling writes the listener's refusal of a list it cannot serve (cmd/listener
// writeListRefilling), with the given Retry-After ("" sends none).
func answerListRefilling(w http.ResponseWriter, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "envoy: the agent list is refilling; try again in a moment", "code": "refilling",
	})
}

// requireEnvoyRefilling requires Dispatch's refilling answer: 503 with the given Retry-After and
// exactly the ENVOY_REFILLING body.
func requireEnvoyRefilling(t *testing.T, response *httptest.ResponseRecorder, retryAfter string) {
	t.Helper()
	want := map[string]string{"code": "ENVOY_REFILLING", "error": "The agent list is refilling. Try again in a moment."}
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s, want 503 ENVOY_REFILLING", response.Code, response.Body.String())
	}
	if got := decodeBody[map[string]string](t, response); !reflect.DeepEqual(got, want) {
		t.Fatalf("body = %v, want %v", got, want)
	}
	if got := response.Header().Get("Retry-After"); got != retryAfter {
		t.Fatalf("Retry-After = %q, want %q", got, retryAfter)
	}
}

// A listener refilling its list answered the read, and said the list will be back: the Agents
// read says so with its own code and the listener's Retry-After (5, the listener's own, when it
// sent none), never an empty list. Any other 503 is still the listener being unavailable.
//
// Each case takes a database of its own, because the listener's answer is stored for every
// server process to read (route_roster) and the two cases run different listeners: sharing one
// database would serve the second case the first one's stored silence, with its Retry-After.
func TestAgentsReportsARefillingListenerAsRefilling(t *testing.T) {
	t.Parallel()
	for retryAfter, want := range map[string]string{"7": "7", "": "5"} {
		database := storetest.Open(t)
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			answerListRefilling(w, retryAfter)
		}))
		t.Cleanup(listener.Close)
		response := dispatchRequest(t, agentsHandlerWithStore(t, listener.URL, database), http.MethodGet, "/api/v1/agents", nil, "alice")
		requireEnvoyRefilling(t, response, want)
	}

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "service starting", "code": "starting"})
	}))
	t.Cleanup(plain.Close)
	response := dispatchRequest(t, agentsHandlerWithStore(t, plain.URL, storetest.Open(t)), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("a 503 without the refilling code: status %d: %s, want ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}
}

// TestTheAgentsListStillAnswersAsBefore: GET /api/v1/agents with no query answers each session as
// it did before the states read existed: every field of its row, tmux_place where the listener
// named one, and last_seen the listener's number on every row, a live one's included, newest
// heartbeat first and then by session id. GET /api/v2/agents pages the same rows.
func TestTheAgentsListStillAnswersAsBefore(t *testing.T) {
	t.Parallel()
	listenerURL, _ := sessionsListener(t, `[
		{"session_id":"ses-stalled","title":"stalled","dir":"/w/s","machine_id":"box-s","host":"host-s","roles":["sre"],"capabilities":["steer"],"state":"unresponsive","last_seen":100},
		{"session_id":"ses-b","title":"b","dir":"/w/b","machine_id":"box-b","roles":[],"capabilities":[],"state":"live","last_seen":300},
		{"session_id":"ses-a","title":"a","dir":"/w/a","machine_id":"box-a","host":"host-a","roles":[],"capabilities":["aside"],"state":"live","last_seen":300,"tmux_place":`+tmuxPlaceWire+`},
		{"session_id":"ses-c","title":"c","dir":"/w/c","machine_id":"box-c","host":"host-c","roles":[],"capabilities":[],"state":"live","last_seen":200}
	]`)
	handler := agentsHandler(t, listenerURL)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents: status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	type listed struct {
		id       string
		lastSeen float64
		state    string
		host     string
	}
	want := []listed{
		{"ses-a", 300, envoy.StateLive, "host-a"},
		{"ses-b", 300, envoy.StateLive, "box-b"},
		{"ses-c", 200, envoy.StateLive, "host-c"},
		{"ses-stalled", 100, envoy.StateUnresponsive, "host-s"},
	}
	fields := []string{"capabilities", "dir", "host", "last_activity", "last_seen", "machine_id", "open_asks", "roles", "session_id", "state", "title"}
	if len(rows) != len(want) {
		t.Fatalf("GET /api/v1/agents lists %d rows, want %d: %s", len(rows), len(want), response.Body.String())
	}
	for index, row := range rows {
		got := listed{}
		got.id, _ = row["session_id"].(string)
		got.lastSeen, _ = row["last_seen"].(float64)
		got.state, _ = row["state"].(string)
		got.host, _ = row["host"].(string)
		if got != want[index] {
			t.Errorf("row %d is %+v, want %+v (newest heartbeat first, then by session id, last_seen the listener's number)", index, got, want[index])
		}
		wantFields := fields
		if got.id == "ses-a" {
			wantFields = slices.Sorted(slices.Values(append(slices.Clone(fields), "tmux_place")))
		}
		if keys := slices.Sorted(maps.Keys(row)); !slices.Equal(keys, wantFields) {
			t.Errorf("row %s carries %v, want %v", got.id, keys, wantFields)
		}
	}

	paged := dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?limit=200", nil, "alice")
	if paged.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/agents: status %d: %s", paged.Code, paged.Body.String())
	}
	if page := decodeBody[statesAnswer](t, paged); page.Total != len(rows) || !reflect.DeepEqual(page.Items, rows) {
		t.Errorf("GET /api/v2/agents answers %+v, want the %d rows GET /api/v1/agents answers", page, len(rows))
	}
}

// statesRig is a server whose Envoy listener's sessions a test of GET /api/v1/agents/states
// changes. The server reads the stored copy of the listener's sessions as a deployment does
// (readRouteRoster), and each change makes that copy stale (expireStoredRoster), so the next read
// asks the listener again, as a read does once the copy is routeRosterTTL old.
type statesRig struct {
	handler  http.Handler
	served   *server
	listener *fakeListener
}

// newStatesRig builds a rig whose listener lists sessions.
func newStatesRig(t *testing.T, sessions ...map[string]any) *statesRig {
	t.Helper()
	listenerURL, listener := newFakeListener(t, nil, sessions)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL})
	return &statesRig{handler: handler, served: served, listener: listener}
}

// change has the listener list what change makes of its sessions, and makes the stored copy of
// them stale.
func (rig *statesRig) change(t *testing.T, change func([]map[string]any) []map[string]any) {
	t.Helper()
	rig.listener.mu.Lock()
	rig.listener.sessions = change(rig.listener.sessions)
	rig.listener.mu.Unlock()
	expireStoredRoster(t, rig.served)
}

// read is one plain GET of target as alice, naming ifNoneMatch in If-None-Match where it is not
// empty.
func (rig *statesRig) read(t *testing.T, target, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	return conditionalReadAs(t, rig.handler, target, "alice", false, ifNoneMatch)
}

// statesSeen is the moment the states tests' sessions last registered, fixed, so two reads of the
// listener's list find the same rows.
const statesSeen = int64(1_764_972_000_000)

// statesRole is the role token the states tests name.
const statesRole = "role-states-t"

// statesSession is a live session as the listener lists it, seen at lastSeen and holding roles.
func statesSession(id string, lastSeen int64, roles ...string) map[string]any {
	return map[string]any{
		"session_id": id, "title": "the session " + id, "dir": "/w/" + id, "machine_id": "listener-a",
		"host": "host-" + id, "roles": append([]string{}, roles...), "capabilities": []string{"steer"},
		"state": envoy.StateLive, "last_seen": lastSeen,
	}
}

// sessionsWith is a change that has the listener list session too, as a session that starts
// registers.
func sessionsWith(session map[string]any) func([]map[string]any) []map[string]any {
	return func(sessions []map[string]any) []map[string]any { return append(sessions, session) }
}

// sessionsWithout is a change that has the listener list the session id no longer, as a session
// that ends leaves.
func sessionsWithout(id string) func([]map[string]any) []map[string]any {
	return func(sessions []map[string]any) []map[string]any {
		return slices.DeleteFunc(sessions, func(session map[string]any) bool { return session["session_id"] == id })
	}
}

// sessionSet is a change that sets key to value on the session id.
func sessionSet(id, key string, value any) func([]map[string]any) []map[string]any {
	return func(sessions []map[string]any) []map[string]any {
		for _, session := range sessions {
			if session["session_id"] == id {
				session[key] = value
			}
		}
		return sessions
	}
}

// statesAnswer is a list envelope as a client reads it: GET /api/v1/agents/states's answer, and
// GET /api/v2/agents's.
type statesAnswer struct {
	Items  []map[string]any `json:"items"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

// sessionIDs are the session_id of each item, in the answer's order.
func (answer statesAnswer) sessionIDs() []string {
	ids := make([]string, len(answer.Items))
	for index, item := range answer.Items {
		ids[index], _ = item["session_id"].(string)
	}
	return ids
}

// item is the item of the session id, and false where the answer lists none.
func (answer statesAnswer) item(id string) (map[string]any, bool) {
	index := slices.IndexFunc(answer.Items, func(item map[string]any) bool { return item["session_id"] == id })
	if index < 0 {
		return nil, false
	}
	return answer.Items[index], true
}

// TestTheStatesReadIsTheSameBytesAcrossAHeartbeat: two live sessions a page names by id register
// again 90 s on, well inside the listener's live window of five minutes, so each stays live. Once
// the stored copy of the listener's sessions has refreshed, a read naming the first read's tag is
// answered 304 with no body, and a plain read answers the first read's bytes. GET
// /api/v1/agents, which carries each session's last_seen, answers other bytes from the same copy,
// so the copy did refresh.
func TestTheStatesReadIsTheSameBytesAcrossAHeartbeat(t *testing.T) {
	t.Parallel()
	rig := newStatesRig(t, statesSession("ses-heart-a", statesSeen), statesSession("ses-heart-b", statesSeen+10_000))
	const target = "/api/v1/agents/states?id=ses-heart-a&id=ses-heart-b"
	first := rig.read(t, target, "")
	tag := listETagOf(t, first, "GET "+target)
	if ids := decodeBody[statesAnswer](t, first).sessionIDs(); !slices.Equal(ids, []string{"ses-heart-a", "ses-heart-b"}) {
		t.Fatalf("UNKNOWN: GET %s lists %v, want both sessions, so the heartbeat reaches no item", target, ids)
	}
	listed := rig.read(t, "/api/v1/agents", "")

	rig.change(t, func(sessions []map[string]any) []map[string]any {
		for _, session := range sessions {
			session["last_seen"] = session["last_seen"].(int64) + 90_000
		}
		return sessions
	})
	again := rig.read(t, target, tag)
	if again.Code != http.StatusNotModified || again.Body.Len() != 0 {
		t.Errorf("GET %s naming the tag %s after the heartbeat answered %d with %d bytes, want 304 and none: %s",
			target, tag, again.Code, again.Body.Len(), again.Body.String())
	}
	if plain := rig.read(t, target, ""); !bytes.Equal(plain.Body.Bytes(), first.Body.Bytes()) {
		t.Errorf("GET %s answers other bytes after the heartbeat: %s", target, whereTheAnswerMoved(first.Body.Bytes(), plain.Body.Bytes()))
	}
	if relisted := rig.read(t, "/api/v1/agents", ""); bytes.Equal(relisted.Body.Bytes(), listed.Body.Bytes()) {
		t.Fatalf("UNKNOWN: GET /api/v1/agents answers the bytes it answered before the heartbeat, %s, so the stored copy "+
			"of the sessions did not refresh and the reads prove nothing", relisted.Body.String())
	}
}

// TestTheStatesReadChangesOnlyWithItsSessions: a change to a session the read names by id, or to
// the holder of a role it names, gives other bytes, so a read naming the tag of the answer before
// the change is answered 200 with the new answer under another tag; a change to a session the read
// does not name and that holds no named role gives the same bytes, so that read is answered 304.
// Every row's change shows in GET /api/v1/agents, read from the same stored copy, so a row whose
// copy did not refresh fails as UNKNOWN rather than passing on the old copy.
func TestTheStatesReadChangesOnlyWithItsSessions(t *testing.T) {
	t.Parallel()
	const (
		named     = "/api/v1/agents/states?id=ses-named-a&id=ses-named-b"
		roleAlone = "/api/v1/agents/states?role=" + statesRole
	)
	a := func() map[string]any { return statesSession("ses-named-a", statesSeen) }
	b := func() map[string]any { return statesSession("ses-named-b", statesSeen) }
	other := func() map[string]any { return statesSession("ses-other", statesSeen) }
	holder := func(id string) map[string]any { return statesSession(id, statesSeen, statesRole) }
	seeds := func(sessions ...func() map[string]any) func() []map[string]any {
		return func() []map[string]any {
			seeded := make([]map[string]any, len(sessions))
			for index, session := range sessions {
				seeded[index] = session()
			}
			return seeded
		}
	}
	lists := func(ids ...string) func(*testing.T, statesAnswer) {
		return func(t *testing.T, answer statesAnswer) {
			t.Helper()
			if got := answer.sessionIDs(); !slices.Equal(got, ids) {
				t.Errorf("the new answer lists %v, want %v", got, ids)
			}
		}
	}
	holds := func(id, key string, value any) func(*testing.T, statesAnswer) {
		return func(t *testing.T, answer statesAnswer) {
			t.Helper()
			if item, listed := answer.item(id); !listed || !reflect.DeepEqual(item[key], value) {
				t.Errorf("the new answer's item of %s is %v, want %s %v", id, item, key, value)
			}
		}
	}
	rows := []struct {
		name   string
		target string
		seed   func() []map[string]any
		change func([]map[string]any) []map[string]any
		// moves is whether the change reaches the answer; shows, where set, holds the new answer.
		moves bool
		shows func(*testing.T, statesAnswer)
	}{
		{name: "a named session joins", target: named, seed: seeds(a),
			change: sessionsWith(b()), moves: true, shows: lists("ses-named-a", "ses-named-b")},
		{name: "a named session leaves", target: named, seed: seeds(a, b),
			change: sessionsWithout("ses-named-b"), moves: true, shows: lists("ses-named-a")},
		{name: "a named session goes unresponsive", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "state", envoy.StateUnresponsive), moves: true,
			shows: func(t *testing.T, answer statesAnswer) {
				t.Helper()
				holds("ses-named-b", "state", envoy.StateUnresponsive)(t, answer)
				holds("ses-named-b", "last_seen", float64(statesSeen))(t, answer)
				holds("ses-named-a", "last_seen", nil)(t, answer)
			}},
		{name: "a named session changes its title", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "title", "a new title"), moves: true, shows: holds("ses-named-b", "title", "a new title")},
		{name: "a named session changes its roles", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "roles", []string{"reviewer"}), moves: true, shows: holds("ses-named-b", "roles", []any{"reviewer"})},
		{name: "a named session changes its capabilities", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "capabilities", []string{"aside", "steer"}), moves: true,
			shows: holds("ses-named-b", "capabilities", []any{"aside", "steer"})},
		{name: "a named session changes its dir", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "dir", "/w/elsewhere"), moves: true, shows: holds("ses-named-b", "dir", "/w/elsewhere")},
		{name: "a named session changes its host", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "host", "host-elsewhere"), moves: true, shows: holds("ses-named-b", "host", "host-elsewhere")},
		{name: "a session takes up a named role", target: "/api/v1/agents/states?id=ses-named-a&role=" + statesRole, seed: seeds(a, other),
			change: sessionSet("ses-other", "roles", []string{statesRole}), moves: true, shows: lists("ses-named-a", "ses-other")},
		{name: "the holder of a role named alone is replaced", target: roleAlone,
			seed: seeds(func() map[string]any { return holder("ses-holder-a") }),
			change: func(sessions []map[string]any) []map[string]any {
				return sessionsWith(holder("ses-holder-b"))(sessionsWithout("ses-holder-a")(sessions))
			},
			moves: true, shows: lists("ses-holder-b")},
		{name: "the last holder of a role named alone leaves", target: roleAlone,
			seed:   seeds(func() map[string]any { return holder("ses-holder-a") }, other),
			change: sessionsWithout("ses-holder-a"), moves: true, shows: lists()},
		{name: "a session the read does not name joins", target: named, seed: seeds(a, b), change: sessionsWith(other())},
		{name: "a session the read does not name leaves", target: named, seed: seeds(a, b, other), change: sessionsWithout("ses-other")},
		{name: "a session the read does not name goes unresponsive", target: named, seed: seeds(a, b, other),
			change: sessionSet("ses-other", "state", envoy.StateUnresponsive)},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStatesRig(t, row.seed()...)
			first := rig.read(t, row.target, "")
			tag := listETagOf(t, first, "GET "+row.target)
			listed := rig.read(t, "/api/v1/agents", "")

			rig.change(t, row.change)
			after := rig.read(t, row.target, tag)
			if relisted := rig.read(t, "/api/v1/agents", ""); bytes.Equal(relisted.Body.Bytes(), listed.Body.Bytes()) {
				t.Fatalf("UNKNOWN: GET /api/v1/agents answers the bytes it answered before the change, %s, so the stored copy "+
					"of the sessions did not refresh and the row proves nothing", relisted.Body.String())
			}
			if !row.moves {
				if after.Code != http.StatusNotModified || after.Body.Len() != 0 {
					t.Errorf("GET %s naming the tag %s it had before the change answered %d %s, want 304 and no body",
						row.target, tag, after.Code, after.Body.String())
				}
				return
			}
			if after.Code != http.StatusOK || bytes.Equal(after.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("GET %s naming the tag %s it had before the change answered %d %s, want 200 and other bytes than %s",
					row.target, tag, after.Code, after.Body.String(), first.Body.String())
			}
			if moved := after.Header().Get("ETag"); moved == tag || moved != bodyETag(after.Body.Bytes()) {
				t.Errorf("GET %s after the change carries ETag %q, want %s, the SHA-256 of the bytes it sent, and not the %s it had before",
					row.target, moved, bodyETag(after.Body.Bytes()), tag)
			}
			if row.shows != nil {
				row.shows(t, decodeBody[statesAnswer](t, after))
			}
		})
	}
}

// TestTheStatesReadOrdersBySessionID: three sessions whose last_seen order is not their id order
// answer in id order, at /api/v1 and at /api/v2 alike, with the same bytes; a session named by id
// that also holds a named role is listed once, and a session neither named nor holding a named role
// is not listed. Each item carries the nine fields of a state row and no other, so neither
// open_asks, last_activity nor the tmux_place the listener named reaches it; last_seen is null for
// a live session and the listener's number for an unresponsive one, and host is machine_id where
// the listener names none.
func TestTheStatesReadOrdersBySessionID(t *testing.T) {
	t.Parallel()
	// Newest heartbeat first would answer ses-order-1, ses-order-3, ses-order-2.
	one := statesSession("ses-order-1", statesSeen+300_000)
	one["tmux_place"] = json.RawMessage(tmuxPlaceWire)
	two := statesSession("ses-order-2", statesSeen+100_000, statesRole)
	two["state"] = envoy.StateUnresponsive
	three := statesSession("ses-order-3", statesSeen+200_000)
	delete(three, "host")
	unnamed := statesSession("ses-order-0", statesSeen+400_000)
	rig := newStatesRig(t, three, one, unnamed, two)

	query := url.Values{"id": {"ses-order-3", "ses-order-1", "ses-order-2"}, "role": {statesRole}}.Encode()
	fields := []string{"capabilities", "dir", "host", "last_seen", "machine_id", "roles", "session_id", "state", "title"}
	var answered []byte
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		target := prefix + "/agents/states?" + query
		response := rig.read(t, target, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d: %s", target, response.Code, response.Body.String())
		}
		answer := decodeBody[statesAnswer](t, response)
		if ids := answer.sessionIDs(); !slices.Equal(ids, []string{"ses-order-1", "ses-order-2", "ses-order-3"}) || answer.Total != 3 {
			t.Errorf("GET %s lists %v (total %d), want ses-order-1, ses-order-2, ses-order-3 once each (total 3)", target, ids, answer.Total)
		}
		if answer.Limit != 100 || answer.Offset != 0 {
			t.Errorf("GET %s answers limit %d and offset %d, want 100 and 0", target, answer.Limit, answer.Offset)
		}
		for _, item := range answer.Items {
			if keys := slices.Sorted(maps.Keys(item)); !slices.Equal(keys, fields) {
				t.Errorf("GET %s answers the item %v, want the fields %v alone", target, item, fields)
			}
		}
		for _, want := range []struct {
			id, key string
			value   any
		}{
			{"ses-order-1", "last_seen", nil},
			{"ses-order-1", "state", envoy.StateLive},
			{"ses-order-2", "last_seen", float64(statesSeen + 100_000)},
			{"ses-order-2", "state", envoy.StateUnresponsive},
			{"ses-order-2", "roles", []any{statesRole}},
			{"ses-order-3", "host", "listener-a"},
			{"ses-order-1", "host", "host-ses-order-1"},
		} {
			if item, listed := answer.item(want.id); !listed || !reflect.DeepEqual(item[want.key], want.value) {
				t.Errorf("GET %s answers the item %v for %s, want %s %v", target, item, want.id, want.key, want.value)
			}
		}
		if answered != nil && !bytes.Equal(answered, response.Body.Bytes()) {
			t.Errorf("GET %s answers %s, and /api/v1 answered %s", target, response.Body.String(), answered)
		}
		answered = response.Body.Bytes()
	}
}

// TestTheStatesReadRefusesABadQuery: at /api/v1 and at /api/v2, a read that names no value, more
// than 100 values in all, an empty value, or a value longer than knownSessionIDMax is 400
// INVALID_QUERY, its text opening with the parameter it names.
func TestTheStatesReadRefusesABadQuery(t *testing.T) {
	t.Parallel()
	rig := newStatesRig(t, statesSession("ses-refused", statesSeen))
	tooMany := url.Values{}
	for index := range 51 {
		tooMany.Add("id", fmt.Sprintf("ses-%d", index))
	}
	for index := range 50 {
		tooMany.Add("role", fmt.Sprintf("role-%d", index))
	}
	long := strings.Repeat("s", knownSessionIDMax+1)
	cases := []struct {
		name, query, names string
	}{
		{"no value", "", "id or role "},
		{"101 values", tooMany.Encode(), "id and role "},
		{"an empty id", "id=ses-refused&id=", "id "},
		{"an empty role", "id=ses-refused&role=", "role "},
		{"an id too long", "id=" + long, "id "},
		{"a role too long", "role=" + long, "role "},
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, refused := range cases {
			target := prefix + "/agents/states"
			if refused.query != "" {
				target += "?" + refused.query
			}
			response := rig.read(t, target, "")
			if response.Code != http.StatusBadRequest {
				t.Errorf("%s: GET %s answered %d %s, want 400 INVALID_QUERY", refused.name, prefix+"/agents/states", response.Code, response.Body.String())
				continue
			}
			if code, text := refusalOf(t, response); code != apicode.InvalidQuery.Name() || !strings.HasPrefix(text, refused.names) {
				t.Errorf("%s: GET %s answered %s %q, want INVALID_QUERY naming %q", refused.name, prefix+"/agents/states", code, text, strings.TrimSpace(refused.names))
			}
		}
	}
}

// TestTheStatesReadAnswersTheListenersRefusals: the states read reads the copy GET
// /api/v1/agents lists, so it answers the same refusals: 503 ENVOY_UNAVAILABLE where Dispatch has
// no listener configured, and 503 ENVOY_REFILLING with the listener's Retry-After while the
// listener refills its list.
func TestTheStatesReadAnswersTheListenersRefusals(t *testing.T) {
	t.Parallel()
	const target = "/api/v1/agents/states?id=ses-refused"
	unconfigured := dispatchRequest(t, agentsHandler(t, ""), http.MethodGet, target, nil, "alice")
	if unconfigured.Code != http.StatusServiceUnavailable || !strings.Contains(unconfigured.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Errorf("GET %s with no listener configured answered %d %s, want 503 ENVOY_UNAVAILABLE", target, unconfigured.Code, unconfigured.Body.String())
	}
	refilling := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answerListRefilling(w, "7") }))
	t.Cleanup(refilling.Close)
	requireEnvoyRefilling(t, dispatchRequest(t, agentsHandler(t, refilling.URL), http.MethodGet, target, nil, "alice"), "7")
}
