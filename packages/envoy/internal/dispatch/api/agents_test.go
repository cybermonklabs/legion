package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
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

// GET /api/v1/agents carries the machine label the listener answered for a session, beside its
// host, which stays where its process runs, and leaves the key out for a session with none, which
// the Agents page lists under its host.
func TestAgentsCarryTheListenersMachineLabelWhereItNamesOne(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[` +
			`{"session_id":"pod","title":"planner","machine_id":"example-listener","host":"example-pod-a","machine_label":"example-devpods","last_seen":200},` +
			`{"session_id":"box","title":"reviewer","machine_id":"example-hub","host":"example-box","last_seen":100}]`))
	}))
	defer listener.Close()

	response := dispatchRequest(t, agentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	if len(rows) != 2 {
		t.Fatalf("rows = %v, want the two sessions", rows)
	}
	if rows[0]["session_id"] != "pod" || rows[0]["machine_label"] != "example-devpods" || rows[0]["host"] != "example-pod-a" {
		t.Fatalf("labelled row = %v, want machine_label example-devpods beside host example-pod-a", rows[0])
	}
	if label, named := rows[1]["machine_label"]; named {
		t.Fatalf("unlabelled row carries machine_label %v, want the key left out", label)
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
// list answers 503 ENVOY_UNAVAILABLE in Dispatch's own words, and that answer, which any API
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
	testcleanup.Add(t, listener.Close)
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

// A listener that refuses its session list with words of its own answers every agents list 503
// ENVOY_UNAVAILABLE in Dispatch's own words, and is asked once within the silence window: the
// second list answers the kept failure without asking again. The listener client's error carries
// the listener's words; they reach neither the answer nor the API's own log, whose line of the
// conversion names the code, the operation and the error's structured fields. A list after the
// window asking the listener again is the cache's own rule (issue_route_status_cache_test.go). The
// window is pastTheRun, so it never closes during the run however slow the machine's second list
// is.
func TestAgentsAnswer503ThroughTheSilenceWindow(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	refusal, err := json.Marshal(map[string]string{"error": canary})
	if err != nil {
		t.Fatal(err)
	}
	var lookups atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		lookups.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(refusal)
	}))
	testcleanup.Add(t, listener.Close)
	_, err = envoy.New(listener.URL).Sessions(t.Context())
	requireCarries(t, "the listener client's session list", err, canary)
	var logs logtest.Buffer
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held(),
		logger: slog.New(slog.NewTextHandler(&logs, nil))})
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
	before := lookups.Load()

	for read := 1; read <= 2; read++ {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		body := response.Body.String()
		if response.Code != http.StatusServiceUnavailable || strings.TrimSpace(body) != `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener did not answer"}` {
			t.Fatalf("agents list %d with the listener down: status %d: %s, want 503 ENVOY_UNAVAILABLE in Dispatch's own words", read, response.Code, body)
		}
	}
	if calls := lookups.Load() - before; calls != 1 {
		t.Fatalf("two agents lists inside the silence window made %d listener calls, want 1", calls)
	}
	requireConversionLog(t, &logs, canary, "dispatch: the Envoy listener did not answer", "ENVOY_UNAVAILABLE", []string{"GET /api/v1/agents"})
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
// ENVOY_UNAVAILABLE at once, in Dispatch's own words, and the request's end reaches the API's own
// log as the conversion's line, with the code, the operation, the error's structured fields and
// the context.Canceled sentinel, and not the answer; the fetch runs on, and the next list is its
// answer.
func TestAnAgentsListWhoseRequestEndsWhileItWaitsOnTheFetchAnswers503(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mux := http.NewServeMux()
	var logs logtest.Buffer
	_, calls, release := heldRosterMux(t, mux, Deps{Store: database, Identity: headerIdentity(database),
		Logger: slog.New(slog.NewTextHandler(&logs, nil))})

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
	testwait.Receive(t, "the agents list to answer once its request ended", answered)
	body := response.Body.String()
	if response.Code != http.StatusServiceUnavailable || strings.TrimSpace(body) != `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener did not answer"}` {
		t.Fatalf("an agents list whose request ended: status %d: %s, want 503 ENVOY_UNAVAILABLE in Dispatch's own words", response.Code, body)
	}
	requireConversionLog(t, &logs, "", "dispatch: the Envoy listener did not answer", "ENVOY_UNAVAILABLE", []string{"GET /api/v1/agents"},
		"context.Canceled")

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
	lifetime, shutdown := context.WithCancel(context.Background())
	shutdown()
	register(mux, lifetime, Deps{Store: database, Identity: headerIdentity(database), Envoy: envoy.New(listenerURL)})

	for read := 1; read <= 2; read++ {
		if got := agentIDs(t, mux); !reflect.DeepEqual(got, []string{"ses-live"}) {
			t.Fatalf("agents list %d during the drain = %v, want the listener's [ses-live]", read, got)
		}
	}
}

func answerListRefilling(w http.ResponseWriter, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "envoy: the agent list is refilling; try again in a moment", "code": "refilling",
	})
}

func requireEnvoyRefilling(t *testing.T, route string, response *httptest.ResponseRecorder, retryAfter string) {
	t.Helper()
	want := map[string]string{"code": "ENVOY_REFILLING", "error": "The agent list is refilling. Try again in a moment."}
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET %s: status=%d body=%s, want 503 ENVOY_REFILLING", route, response.Code, response.Body.String())
	}
	path, _, _ := strings.Cut(route, "?")
	wantType := ""
	for _, declared := range readOnlyTable() {
		if declared.Method == http.MethodGet && declared.Pattern == path {
			wantType = declared.refusalForm().ContentType()
			break
		}
	}
	if wantType == "" {
		t.Fatalf("GET %s has no declared route", route)
	}
	if got := response.Header().Get("Content-Type"); got != wantType {
		t.Fatalf("GET %s: answered under %q, want its declared form %s", route, got, wantType)
	}
	if wantType == apirefusal.ProblemContentType {
		problem := decodeBody[dispatchwire.Problem](t, response)
		if problem.Type != dispatchwire.ProblemType(want["code"]) || problem.Title != http.StatusText(http.StatusServiceUnavailable) ||
			problem.Status != http.StatusServiceUnavailable || problem.Detail != want["error"] {
			t.Fatalf("GET %s: problem = %+v, want the 503 ENVOY_REFILLING problem", route, problem)
		}
		if code, text := refusalOf(t, response); code != want["code"] || text != want["error"] {
			t.Fatalf("GET %s: refusal %s %q, want %s %q", route, code, text, want["code"], want["error"])
		}
	} else {
		if got := decodeBody[map[string]string](t, response); !reflect.DeepEqual(got, want) {
			t.Fatalf("GET %s: body = %v, want %v", route, got, want)
		}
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
		testcleanup.Add(t, listener.Close)
		handler := agentsHandlerWithStore(t, listener.URL, database)
		for _, path := range []string{"/api/v1/agents", "/api/v2/agents"} {
			response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			requireEnvoyRefilling(t, path, response, want)
		}
	}

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "service starting", "code": "starting"})
	}))
	testcleanup.Add(t, plain.Close)
	response := dispatchRequest(t, agentsHandlerWithStore(t, plain.URL, storetest.Open(t)), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("a 503 without the refilling code: status %d: %s, want ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}
}
