package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func keyedRequest(t *testing.T, handler http.Handler, method, target string, body any, login, key string) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request body: %v", err)
		}
		data = encoded
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

type keyedRig struct {
	handler  http.Handler
	database *store.Store
	server   *server
	runs     atomic.Int32
}

const keyedRigPattern = "/test/{thing}/writes"

func newKeyedRig(t *testing.T, answer func(run int32, w http.ResponseWriter, r *http.Request)) *keyedRig {
	t.Helper()
	return newKeyedRigAt(t, keyedRigPattern, answer)
}

func newKeyedRigAt(t *testing.T, pattern string, answer func(run int32, w http.ResponseWriter, r *http.Request)) *keyedRig {
	t.Helper()
	return newKeyedRigWith(t, testServerOptions{}, pattern, answer)
}

func newKeyedRigWith(t *testing.T, options testServerOptions, pattern string, answer func(run int32, w http.ResponseWriter, r *http.Request)) *keyedRig {
	t.Helper()
	_, database, _, served := newRegisteredTestServer(t, options)
	rig := &keyedRig{database: database, server: served}
	mux := http.NewServeMux()
	route := v1Route(served, keyedRigRoute(pattern))
	mux.HandleFunc(http.MethodPost+" "+pattern, routeContext(served.gateCallerScopes(route, served.keyedWrites(
		route,
		func(w http.ResponseWriter, r *http.Request) { answer(rig.runs.Add(1), w, r) },
	))))
	rig.handler = mux
	return rig
}

func (rig *keyedRig) v2Writes(write http.HandlerFunc) http.Handler {
	route := mountRow(routeRow{
		Method: http.MethodPost, Pattern: "/test/{thing}/writes", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
	})[0]
	gated := rig.server.gateCallerScopes(route, rig.server.keyedWrites(route, write))
	mux := http.NewServeMux()
	mux.HandleFunc(route.Method+" "+route.Pattern,
		routeContext(withAPIVersion(apiV2, rig.server.addInvocationStepsToRefusals(route, gated))))
	return mux
}

func keyedRigRoute(pattern string) routeDecl {
	route := routeDecl{Method: http.MethodPost, Pattern: pattern, Caller: callerRule{Kind: callerSignedIn}}
	if declared, held := declaredRoute(http.MethodPost + " " + pattern); held {
		route.BodyLimit, route.Reread = declared.BodyLimit, declared.Reread
		route.AnswerHoldsSecret, route.RefusesClosedOwner = declared.AnswerHoldsSecret, declared.RefusesClosedOwner
	}
	return route
}

func (rig *keyedRig) send(t *testing.T, thing string, body any, login, key string) *httptest.ResponseRecorder {
	t.Helper()
	return keyedRequest(t, rig.handler, http.MethodPost, "/test/"+thing+"/writes", body, login, key)
}

func (rig *keyedRig) rows(t *testing.T) int {
	t.Helper()
	return countRequestKeys(t, rig.database)
}

func countRequestKeys(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from request_keys`).Scan(&count); err != nil {
		t.Fatalf("count request keys: %v", err)
	}
	return count
}

func answerRun(run int32, w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusCreated, map[string]int32{"run": run})
}

func replayed(response *httptest.ResponseRecorder) bool {
	return response.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"
}

func refusalOf(t *testing.T, response *httptest.ResponseRecorder) (code, text string) {
	t.Helper()
	refusal := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	return refusal.Code, refusal.Error
}

func heldUntilReleased(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	release := make(chan struct{})
	once := sync.OnceFunc(func() { close(release) })
	heldReleases.Lock()
	heldReleases.byTest[t] = append(heldReleases.byTest[t], once)
	heldReleases.Unlock()
	testcleanup.Add(t, func() {
		once()
		heldReleases.Lock()
		delete(heldReleases.byTest, t)
		heldReleases.Unlock()
	})
	return release, once
}

var heldReleases = struct {
	sync.Mutex
	byTest map[testing.TB][]func()
}{byTest: map[testing.TB][]func(){}}

func releaseHeld(t testing.TB) {
	heldReleases.Lock()
	releases := heldReleases.byTest[t]
	heldReleases.Unlock()
	for _, release := range releases {
		release()
	}
}

func TestARepeatUnderAKeyReplaysTheFirstAnswerAndRunsOnce(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	first := rig.send(t, "a", map[string]any{"n": 1}, "alice", "press-1")
	if first.Code != http.StatusCreated || replayed(first) {
		t.Fatalf("first: status=%d replayed=%v body=%s, want 201 run fresh", first.Code, replayed(first), first.Body.String())
	}
	for _, key := range []string{"press-1", `"press-1"`} {
		repeat := rig.send(t, "a", map[string]any{"n": 1}, "alice", key)
		if repeat.Code != http.StatusCreated || !replayed(repeat) || repeat.Body.String() != first.Body.String() ||
			repeat.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("repeat under %s: status=%d replayed=%v type=%q body=%s, want the first answer replayed",
				key, repeat.Code, replayed(repeat), repeat.Header().Get("Content-Type"), repeat.Body.String())
		}
	}
	if runs := rig.runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

// If this test fails because it is brittle, delete it.
func TestAKeyReusedForAnotherRequestIsRefused(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	if first := rig.send(t, "a", map[string]any{"n": 1}, "alice", "reused"); first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	before := databaseFingerprint(t, rig.database)
	want := contracts.IdempotencyKeyHeader + ` "reused" was already used for a different request; this request was not run: a changed request needs a new key`
	for name, request := range map[string]struct {
		target string
		body   any
	}{
		"another body":       {"/test/a/writes", map[string]any{"n": 2}},
		"another path value": {"/test/b/writes", map[string]any{"n": 1}},
		"another query":      {"/test/a/writes?dry_run=true", map[string]any{"n": 1}},
	} {
		t.Run(name, func(t *testing.T) {
			response := keyedRequest(t, rig.handler, http.MethodPost, request.target, request.body, "alice", "reused")
			code, text := refusalOf(t, response)
			if response.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused || text != want {
				t.Fatalf("status=%d code=%s error=%q, want 422 %s and %q, which name nothing of the first request",
					response.Code, code, text, contracts.IdempotencyKeyReused, want)
			}
		})
	}
	assertUnchanged(t, "a reused key", before, databaseFingerprint(t, rig.database))
	if runs := rig.runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

func TestARepeatWhileTheFirstRunsIsInFlight(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	release, releaseOnce := heldUntilReleased(t)
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			close(running)
			<-release
		}
		answerRun(run, w, r)
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "a", map[string]any{"n": 1}, "alice", "slow") }()
	testwait.Receive(t, "the held keyed handler to run", running)

	repeat := rig.send(t, "a", map[string]any{"n": 1}, "alice", "slow")
	if code, _ := refusalOf(t, repeat); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight ||
		repeat.Header().Get("Retry-After") != "1" {
		t.Fatalf("a repeat in flight: status=%d code=%s retry-after=%q, want 409 %s with Retry-After: 1",
			repeat.Code, code, repeat.Header().Get("Retry-After"), contracts.IdempotencyKeyInFlight)
	}
	releaseOnce()
	first := awaitResponse(t, answered)
	after := rig.send(t, "a", map[string]any{"n": 1}, "alice", "slow")
	if after.Code != http.StatusCreated || !replayed(after) || after.Body.String() != first.Body.String() {
		t.Fatalf("a repeat once answered: status=%d body=%s, want the first answer %s", after.Code, after.Body.String(), first.Body.String())
	}
	if runs := rig.runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

func TestConcurrentAttemptsUnderOneKeyRunOnce(t *testing.T) {
	t.Parallel()
	release, releaseOnce := heldUntilReleased(t)
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			<-release
		}
		answerRun(run, w, r)
	})
	const attempts = 8
	responses := make(chan *httptest.ResponseRecorder, attempts)
	for range attempts {
		go func() { responses <- rig.send(t, "a", map[string]any{"n": 1}, "alice", "race") }()
	}
	var answers [attempts]*httptest.ResponseRecorder
	for i := range answers[:attempts-1] {
		answers[i] = awaitResponse(t, responses)
	}
	releaseOnce()
	answers[attempts-1] = awaitResponse(t, responses)
	fresh := 0
	for _, response := range answers {
		switch {
		case response.Code == http.StatusCreated && !replayed(response):
			fresh++
		case response.Code == http.StatusCreated && replayed(response):
		case response.Code == http.StatusConflict:
			if code, _ := refusalOf(t, response); code != contracts.IdempotencyKeyInFlight {
				t.Errorf("409 %s, want %s", code, contracts.IdempotencyKeyInFlight)
			}
		default:
			t.Errorf("status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if fresh != 1 || rig.runs.Load() != 1 {
		t.Fatalf("%d fresh answers and %d runs, want one of each", fresh, rig.runs.Load())
	}
}

func TestOnlyAVerdictIsStored(t *testing.T) {
	t.Parallel()
	for _, status := range []int{
		http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusUnauthorized,
		http.StatusRequestTimeout, http.StatusTooManyRequests,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
				if run == 1 {
					WriteJSON(w, status, errorBody{Code: "SOMETHING", Error: "this attempt"})
					return
				}
				answerRun(run, w, r)
			})
			if first := rig.send(t, "a", nil, "alice", "k"); first.Code != status {
				t.Fatalf("first: status=%d, want %d", first.Code, status)
			}
			if rows := rig.rows(t); rows != 0 {
				t.Fatalf("a %d left %d key rows, want none", status, rows)
			}
			again := rig.send(t, "a", nil, "alice", "k")
			if again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2 {
				t.Fatalf("the next attempt: status=%d replayed=%v runs=%d, want the handler run again", again.Code, replayed(again), rig.runs.Load())
			}
		})
	}
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			rig := newKeyedRig(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
				WriteJSON(w, status, errorBody{Code: "REFUSED", Error: "refused"})
			})
			first := rig.send(t, "a", nil, "alice", "k")
			again := rig.send(t, "a", nil, "alice", "k")
			if again.Code != status || !replayed(again) || again.Body.String() != first.Body.String() || rig.runs.Load() != 1 {
				t.Fatalf("a repeat of a %d: status=%d replayed=%v runs=%d, want the refusal replayed", status, again.Code, replayed(again), rig.runs.Load())
			}
		})
	}
	rig := newKeyedRig(t, func(int32, http.ResponseWriter, *http.Request) {})
	rig.send(t, "a", nil, "alice", "k")
	if again := rig.send(t, "a", nil, "alice", "k"); again.Code != http.StatusOK || !replayed(again) || again.Body.Len() != 0 || rig.runs.Load() != 1 {
		t.Fatalf("a repeat of an empty answer: status=%d body=%q runs=%d", again.Code, again.Body.String(), rig.runs.Load())
	}
}

func TestTheKeyedLayerKeeps503CheckStatesUnsettledAndReleasesAnyOther503(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		code string
		kept bool
	}{
		{contracts.CheckStatesUnsettled, true},
		{"DATABASE_UNAVAILABLE", false},
	} {
		rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
			if run == 1 {
				WriteJSON(w, http.StatusServiceUnavailable, errorBody{Code: row.code, Error: "the first attempt"})
				return
			}
			answerRun(run, w, r)
		})
		first := rig.send(t, "a", nil, "alice", "k")
		again := rig.send(t, "a", nil, "alice", "k")
		switch {
		case first.Code != http.StatusServiceUnavailable:
			t.Fatalf("503 %s: the first attempt answered %d", row.code, first.Code)
		case row.kept && (again.Code != http.StatusServiceUnavailable || !replayed(again) || again.Body.String() != first.Body.String() || rig.runs.Load() != 1):
			t.Fatalf("503 %s: the repeat answered %d replayed=%v after %d runs, want the 503 replayed and one run", row.code, again.Code, replayed(again), rig.runs.Load())
		case !row.kept && (again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2):
			t.Fatalf("503 %s: the repeat answered %d replayed=%v after %d runs, want the key released and the request run again", row.code, again.Code, replayed(again), rig.runs.Load())
		}
	}
}

func TestAPanickingHandlerReleasesItsKey(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			panic("the handler's own failure")
		}
		answerRun(run, w, r)
	})
	func() {
		defer func() {
			if recovered := recover(); recovered != "the handler's own failure" {
				t.Fatalf("recovered %v, want the handler's panic carried on to net/http", recovered)
			}
		}()
		rig.send(t, "a", nil, "alice", "k")
	}()
	if rows := rig.rows(t); rows != 0 {
		t.Fatalf("a panic left %d key rows, want none", rows)
	}
	if again := rig.send(t, "a", nil, "alice", "k"); again.Code != http.StatusCreated || rig.runs.Load() != 2 {
		t.Fatalf("the next attempt: status=%d runs=%d, want the request run again", again.Code, rig.runs.Load())
	}
}

// If this test fails because it is brittle, delete it.
func TestAKeyBelongsToItsLogin(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	alices := rig.send(t, "a", nil, "alice", "shared")
	if bobs := rig.send(t, "a", nil, "bob", "shared"); bobs.Code != http.StatusCreated || replayed(bobs) {
		t.Fatalf("bob under alice's key: status=%d replayed=%v, want a run of his own", bobs.Code, replayed(bobs))
	}
	if again := rig.send(t, "a", nil, "Alice", "shared"); !replayed(again) || again.Body.String() != alices.Body.String() {
		t.Fatalf("Alice's repeat: replayed=%v body=%s, want alice's answer %s", replayed(again), again.Body.String(), alices.Body.String())
	}
	request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set(contracts.IdempotencyKeyHeader, "shared")
	agent := httptest.NewRecorder()
	rig.handler.ServeHTTP(agent, request)
	if agent.Code != http.StatusCreated || replayed(agent) {
		t.Fatalf("the shared agent token under the key: status=%d replayed=%v, want a run of its own", agent.Code, replayed(agent))
	}
	if runs := rig.runs.Load(); runs != 3 {
		t.Fatalf("the handler ran %d times, want alice's, bob's and the agent's", runs)
	}

	owner, service := "Carol@example.com", "system:serviceaccount:legion:worker"
	run := &oauthwire.Run{Repository: "example-org/example-repo", CheckRun: 97}
	for name, test := range map[string]struct {
		actor model.Actor
		human bool
		want  string
	}{
		"a person":                {model.Actor{Kind: "user", ID: " Carol@Example.com "}, true, "carol@example.com"},
		"that person's own token": {model.Actor{Kind: "session", Owner: &owner}, false, "carol@example.com"},
		"a CI job's results token": {model.Actor{Kind: "session", Owner: &owner, Credential: &model.Credential{ResultsOnly: true, CI: run}},
			false, "ci-run:example-org/example-repo#97"},
		"a service token":        {model.Actor{Service: &service}, false, "service:" + service},
		"the shared agent token": {model.Actor{}, false, requestKeyAgentToken},
	} {
		if got := requestKeyLogin(test.actor, test.human); got != test.want {
			t.Errorf("%s's keys belong to %q, want %q", name, got, test.want)
		}
	}
}

func TestAKeyPastItsWindowIsUnusedAgain(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	rig.send(t, "a", nil, "alice", "old")
	rig.send(t, "a", nil, "alice", "new")
	age := func(key string) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(context.Background(),
			`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, key); err != nil {
			t.Fatalf("age %s: %v", key, err)
		}
	}
	age("old")
	if err := sweepRequestKeys(context.Background(), rig.database.Pool); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var kept []string
	rows, err := rig.database.Pool.Query(context.Background(), `select idempotency_key from request_keys`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, key)
	}
	if !equalStrings(kept, []string{"new"}) {
		t.Fatalf("after the sweep the keys are %v, want the one inside its window", kept)
	}
	if again := rig.send(t, "a", nil, "alice", "old"); replayed(again) || rig.runs.Load() != 3 {
		t.Fatalf("a swept key: replayed=%v runs=%d, want the request run again", replayed(again), rig.runs.Load())
	}
	age("new")
	if again := rig.send(t, "a", nil, "alice", "new"); replayed(again) || rig.runs.Load() != 4 {
		t.Fatalf("a key past its window, not yet swept: replayed=%v runs=%d, want the request run again", replayed(again), rig.runs.Load())
	}
}

func TestAWriteWithoutAKeyRunsEachTime(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	for range 2 {
		response := rig.send(t, "a", map[string]any{"n": 1}, "alice", "")
		if response.Code != http.StatusCreated || replayed(response) || response.Header().Get(contracts.IdempotencyKeyHeader) != "" {
			t.Fatalf("a keyless write: status=%d replayed=%v key=%q", response.Code, replayed(response), response.Header().Get(contracts.IdempotencyKeyHeader))
		}
	}
	if runs, rows := rig.runs.Load(), rig.rows(t); runs != 2 || rows != 0 {
		t.Fatalf("two keyless writes ran %d times and left %d key rows, want 2 and none", runs, rows)
	}
}

func TestEveryKeyedAnswerNamesItsKey(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	var slowRuns atomic.Int32
	release, releaseOnce := heldUntilReleased(t)
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		switch {
		case r.PathValue("thing") == "broken":
			WriteJSON(w, http.StatusInternalServerError, errorBody{Code: "BROKEN", Error: "the handler's own failure"})
		case r.PathValue("thing") == "empty":
			w.WriteHeader(http.StatusNoContent)
		case r.PathValue("thing") == "large":
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, strings.Repeat("x", keyedAnswerKept+10))
		case r.PathValue("thing") == "slow":
			if slowRuns.Add(1) == 1 {
				close(running)
				<-release
			}
			answerRun(run, w, r)
		default:
			answerRun(run, w, r)
		}
	})
	names := func(name string, response *httptest.ResponseRecorder, status int, key string) {
		t.Helper()
		if response.Code != status || response.Header().Get(contracts.IdempotencyKeyHeader) != key {
			t.Errorf("%s: status=%d key=%q, want %d naming %q", name, response.Code, response.Header().Get(contracts.IdempotencyKeyHeader), status, key)
		}
	}
	names("a run", rig.send(t, "a", nil, "alice", "echo-1"), http.StatusCreated, "echo-1")
	names("a replay", rig.send(t, "a", nil, "alice", `"echo-1"`), http.StatusCreated, "echo-1")
	names("a reused key", rig.send(t, "b", nil, "alice", "echo-1"), http.StatusUnprocessableEntity, "echo-1")
	names("a 5xx", rig.send(t, "broken", nil, "alice", "echo-2"), http.StatusInternalServerError, "echo-2")
	names("a 204", rig.send(t, "empty", nil, "alice", "echo-4"), http.StatusNoContent, "echo-4")
	names("a 204 replayed", rig.send(t, "empty", nil, "alice", "echo-4"), http.StatusNoContent, "echo-4")
	names("an answer past the kept size", rig.send(t, "large", nil, "alice", "echo-5"), http.StatusCreated, "echo-5")
	names("its replay, its status alone", rig.send(t, "large", nil, "alice", "echo-5"), http.StatusCreated, "echo-5")
	names("a quoted first request", rig.send(t, "a", nil, "alice", `"echo-6"`), http.StatusCreated, "echo-6")
	names("legacy whitespace normalization", rig.send(t, "a", nil, "alice", "\u00a0\"echo-7\"\u00a0"), http.StatusCreated, "echo-7")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "slow", nil, "alice", "echo-3") }()
	testwait.Receive(t, "the held keyed handler to run", running)
	names("a key in flight", rig.send(t, "slow", nil, "alice", "echo-3"), http.StatusConflict, "echo-3")
	releaseOnce()
	names("the slow run", awaitResponse(t, answered), http.StatusCreated, "echo-3")
}

func TestV2KeyOutcomesEchoTheCurrentRequest(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	release, releaseOnce := heldUntilReleased(t)
	rig := newWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
		if r.PathValue("thing") == "slow" {
			close(running)
			<-release
		}
		if err := write(r.Context(), nil); err != nil {
			t.Errorf("write: %v", err)
			return
		}
		if r.PathValue("thing") == "large" {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, strings.Repeat("x", keyedAnswerKept+1))
			return
		}
		answerRun(run, w, r)
	})
	rig.handler = withAPIVersion(apiV2, rig.handler.ServeHTTP)
	names := func(name string, response *httptest.ResponseRecorder, status int, code, key string) {
		t.Helper()
		if response.Code != status || response.Header().Get(contracts.IdempotencyKeyHeader) != key {
			t.Errorf("%s: status=%d key=%q body=%s, want %d naming %q", name, response.Code, response.Header().Get(contracts.IdempotencyKeyHeader), response.Body.String(), status, key)
		}
		if code != "" && decodeBody[errorBody](t, response).Code != code {
			t.Errorf("%s: body=%s, want %s", name, response.Body.String(), code)
		}
	}
	names("a run", rig.send(t, "a", nil, "alice", "echo-1"), http.StatusCreated, "", "echo-1")
	names("a different request", rig.send(t, "b", nil, "alice", `"echo-1"`), http.StatusUnprocessableEntity, "KEY_REUSED", `"echo-1"`)
	loseAnswer(t, rig.database, "echo-1")
	names("a committed write", rig.send(t, "a", nil, "alice", `"echo-1"`), http.StatusConflict, "KEY_COMMITTED", `"echo-1"`)
	large := rig.send(t, "large", nil, "alice", `"echo-large"`)
	names("a streamed answer", large, http.StatusCreated, "", `"echo-large"`)
	if large.Body.Len() != keyedAnswerKept+1 {
		t.Fatalf("streamed answer: %d bytes, want %d", large.Body.Len(), keyedAnswerKept+1)
	}
	names("an answer not kept", rig.send(t, "large", nil, "alice", "echo-large"), http.StatusCreated, "ANSWER_NOT_KEPT", "echo-large")

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "slow", nil, "alice", "echo-2") }()
	testwait.Receive(t, "the first v2 keyed write to run", running)
	names("a drained repeat", rig.send(t, "slow", nil, "alice", `"echo-2"`), http.StatusConflict, "KEY_IN_FLIGHT", `"echo-2"`)
	request := jsonRequest(t, http.MethodPost, "/test/slow/writes", map[string]any{"not": "read"}, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, `"echo-2"`)
	request.Header.Set("Expect", "100-continue")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	names("an Expect-continue repeat", response, http.StatusConflict, "KEY_IN_FLIGHT", `"echo-2"`)
	releaseOnce()
	names("the first slow write", awaitResponse(t, answered), http.StatusCreated, "", "echo-2")
	if runs, writes := rig.runs.Load(), rig.writes(t); runs != 3 || len(writes) != 3 {
		t.Fatalf("the handlers ran %d times and wrote %v, want the three original writes", runs, writes)
	}
}

func TestV2PreKeyLookupFailureEchoesTheCurrentRequest(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	request := admitCaller(httptest.NewRequestWithContext(ctx, http.MethodPost, "/test/a/writes", nil), resolvedCaller{
		actor: model.Actor{Kind: "user", ID: "alice"}, human: true,
	})
	request.Header.Set(contracts.IdempotencyKeyHeader, `"lookup-1"`)
	request.Header.Set(contracts.GoingRunHeader, "not-a-run")
	response := httptest.NewRecorder()
	withAPIVersion(apiV2, rig.server.withinGoingRun(rig.handler.ServeHTTP, true))(response, request)
	if response.Code != http.StatusInternalServerError || response.Header().Get(contracts.IdempotencyKeyHeader) != `"lookup-1"` {
		t.Fatalf("lookup failure: status=%d key=%q body=%s, want 500 naming the current quoted key", response.Code, response.Header().Get(contracts.IdempotencyKeyHeader), response.Body.String())
	}
	if runs, rows := rig.runs.Load(), rig.rows(t); runs != 0 || rows != 0 {
		t.Fatalf("lookup failure ran %d handlers and left %d keys, want none", runs, rows)
	}
}

func TestAMalformedKeyIsRefusedBeforeAnythingRuns(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	for name, values := range map[string][]string{
		"a space":              {"press 1"},
		"a slash":              {"press/1"},
		"past 128 characters":  {strings.Repeat("k", contracts.IdempotencyKeyMax+1)},
		"empty":                {""},
		"empty quotes":         {`""`},
		"an unclosed quote":    {`"press-1`},
		"two headers":          {"press-1", "press-2"},
		"a quoted inner quote": {`"pre"ss"`},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
			request.Header.Set("X-Dispatch-User", "alice")
			for _, value := range values {
				request.Header.Add(contracts.IdempotencyKeyHeader, value)
			}
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != contracts.IdempotencyKeyInvalid {
				t.Fatalf("status=%d code=%s, want 400 %s", response.Code, code, contracts.IdempotencyKeyInvalid)
			}
		})
	}
	if runs := rig.runs.Load(); runs != 0 {
		t.Fatalf("the handler ran %d times for refused keys", runs)
	}
	for _, key := range []string{strings.Repeat("k", contracts.IdempotencyKeyMax), "A1._:-z", `"A1._:-y"`} {
		if response := rig.send(t, "a", nil, "alice", key); response.Code != http.StatusCreated {
			t.Fatalf("key %q: status=%d body=%s, want 201", key, response.Code, response.Body.String())
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestALapsedHolderIsTakenOver(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	release, releaseOnce := heldUntilReleased(t)
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			close(running)
			<-release
		}
		answerRun(run, w, r)
	})
	rig.server.requestKeyRenewal = pastTheRun
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "a", nil, "alice", "stalled") }()
	testwait.Receive(t, "the held keyed handler to run", running)
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update request_keys set leased_at = now() - interval '2 minutes'`); err != nil {
		t.Fatalf("lapse the lease: %v", err)
	}
	takeover := rig.send(t, "a", nil, "alice", "stalled")
	if takeover.Code != http.StatusCreated || replayed(takeover) || !strings.Contains(takeover.Body.String(), `"run":2`) {
		t.Fatalf("the repeat past the lease: status=%d body=%s, want the request run as run 2", takeover.Code, takeover.Body.String())
	}
	releaseOnce()
	if first := awaitResponse(t, answered); first.Code != http.StatusCreated || !strings.Contains(first.Body.String(), `"run":1`) {
		t.Fatalf("the slow holder's own answer: status=%d body=%s, want run 1", first.Code, first.Body.String())
	}
	if again := rig.send(t, "a", nil, "alice", "stalled"); !replayed(again) || again.Body.String() != takeover.Body.String() {
		t.Fatalf("a later repeat: replayed=%v body=%s, want the takeover's answer %s", replayed(again), again.Body.String(), takeover.Body.String())
	}
}

type rigWrite func(ctx context.Context, held func()) error

func newWritingRig(t *testing.T, answer func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite)) *keyedRig {
	t.Helper()
	return newWritingRigWith(t, testServerOptions{}, answer)
}

func newWritingRigWith(t *testing.T, options testServerOptions, answer func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite)) *keyedRig {
	t.Helper()
	var database *store.Store
	rig := newKeyedRigWith(t, options, keyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		answer(run, w, r, func(ctx context.Context, held func()) error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `insert into keyed_rig_writes (run) values ($1)`, run); err != nil {
				return err
			}
			if held != nil {
				held()
			}
			return tx.Commit(ctx)
		})
	})
	database = rig.database
	if _, err := database.Pool.Exec(context.Background(), `create table keyed_rig_writes (run integer not null)`); err != nil {
		t.Fatalf("create the rig's table: %v", err)
	}
	return rig
}

func (rig *keyedRig) writes(t *testing.T) []int32 {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `select run from keyed_rig_writes order by run`)
	if err != nil {
		t.Fatalf("read the rig's writes: %v", err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the rig's writes: %v", err)
	}
	return runs
}

func loseAnswer(t *testing.T, database *store.Store, key string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update request_keys set status = null, headers = null, response = null,
		       leased_at = now() - interval '2 minutes'
		where idempotency_key = $1
	`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lose %s's answer: %v (%d rows)", key, err, tag.RowsAffected())
	}
}

func committedAt(t *testing.T, database *store.Store, key string) bool {
	t.Helper()
	var committed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select committed_at is not null from request_keys where idempotency_key = $1`, key,
	).Scan(&committed); err != nil {
		t.Fatalf("read %s's mark: %v", key, err)
	}
	return committed
}

func TestACommittedWriteWhoseAnswerWasLostIsNeverRunAgain(t *testing.T) {
	t.Parallel()
	rig := newWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
		if err := write(r.Context(), nil); err != nil {
			t.Errorf("write: %v", err)
		}
		answerRun(run, w, r)
	})
	if first := rig.send(t, "a", nil, "alice", "landed"); first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	if !committedAt(t, rig.database, "landed") {
		t.Fatal("the write committed, and its key is not marked committed")
	}
	loseAnswer(t, rig.database, "landed")

	repeat := rig.send(t, "a", nil, "alice", "landed")
	code, text := refusalOf(t, repeat)
	if repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted ||
		repeat.Header().Get(contracts.IdempotencyKeyHeader) != "landed" || repeat.Header().Get("Retry-After") != "" ||
		!strings.Contains(text, "landed") || !strings.Contains(text, "POST /test/a/writes") {
		t.Fatalf("a repeat after the lost answer: status=%d code=%s error=%q retry-after=%q, want 409 %s naming the key and the request",
			repeat.Code, code, text, repeat.Header().Get("Retry-After"), contracts.IdempotencyKeyCommitted)
	}
	if runs, writes := rig.runs.Load(), rig.writes(t); runs != 1 || len(writes) != 1 {
		t.Fatalf("the handler ran %d times and wrote %v, want once and one row", runs, writes)
	}
}

func TestAReadOnlyTransactionMarksNothing(t *testing.T) {
	t.Parallel()
	var database *store.Store
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		tx, err := database.Pool.Begin(r.Context())
		if err != nil {
			t.Errorf("begin: %v", err)
			return
		}
		defer tx.Rollback(r.Context())
		if err := tx.QueryRow(r.Context(), `select count(*) from request_keys`).Scan(new(int)); err != nil {
			t.Errorf("read: %v", err)
		}
		if err := tx.Commit(r.Context()); err != nil {
			t.Errorf("commit a read: %v", err)
		}
		answerRun(run, w, r)
	})
	database = rig.database
	rig.send(t, "a", nil, "alice", "read")
	if committedAt(t, database, "read") {
		t.Fatal("a transaction that only read marked its key committed")
	}
	loseAnswer(t, database, "read")
	if again := rig.send(t, "a", nil, "alice", "read"); again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2 {
		t.Fatalf("a repeat after a read-only request's lost answer: status=%d runs=%d, want the request run again", again.Code, rig.runs.Load())
	}
}

func TestAFailureAfterACommittedWriteIsAnsweredCommitted(t *testing.T) {
	t.Parallel()
	rig := newWritingRig(t, func(_ int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
		if err := write(r.Context(), nil); err != nil {
			t.Errorf("write: %v", err)
		}
		WriteJSON(w, http.StatusInternalServerError, errorBody{Code: "AFTER_THE_WRITE", Error: "failed after the write"})
	})
	if first := rig.send(t, "a", nil, "alice", "half"); first.Code != http.StatusInternalServerError {
		t.Fatalf("first: status=%d, want 500", first.Code)
	}
	again := rig.send(t, "a", nil, "alice", "half")
	if code, _ := refusalOf(t, again); again.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
		t.Fatalf("the next attempt: status=%d body=%s, want 409 %s at once", again.Code, again.Body.String(), contracts.IdempotencyKeyCommitted)
	}
	if runs, writes := rig.runs.Load(), rig.writes(t); runs != 1 || len(writes) != 1 {
		t.Fatalf("the handler ran %d times and wrote %v, want once and one row", runs, writes)
	}
}

func TestAHolderThatLostItsKeyCommitsNoWrite(t *testing.T) {
	t.Parallel()
	holding := make(chan struct{})
	release, releaseOnce := heldUntilReleased(t)
	slow := make(chan error, 1)
	rig := newWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
		var held func()
		if run == 1 {
			held = func() {
				close(holding)
				<-release
			}
		}
		err := write(r.Context(), held)
		if run == 1 {
			slow <- err
		}
		if err != nil {
			s := &server{}
			s.writeHandlerError(w, r, err)
			return
		}
		answerRun(run, w, r)
	})
	rig.server.requestKeyRenewal = pastTheRun
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "a", nil, "alice", "slow-write") }()
	testwait.Receive(t, "the keyed handler to hold its write", holding)
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update request_keys set leased_at = now() - interval '2 minutes'`); err != nil {
		t.Fatalf("lapse the lease: %v", err)
	}
	if takeover := rig.send(t, "a", nil, "alice", "slow-write"); takeover.Code != http.StatusCreated || !strings.Contains(takeover.Body.String(), `"run":2`) {
		t.Fatalf("the repeat past the lease: status=%d body=%s, want run 2", takeover.Code, takeover.Body.String())
	}
	releaseOnce()
	if err := testwait.Receive(t, "the old holder's commit result", slow); !errors.Is(err, errRequestKeyTakenOver) {
		t.Fatalf("the slow holder's commit = %v, want %v", err, errRequestKeyTakenOver)
	}
	if first := awaitResponse(t, answered); first.Code != http.StatusConflict {
		t.Fatalf("the slow holder's answer: status=%d body=%s, want 409", first.Code, first.Body.String())
	}
	if writes := rig.writes(t); len(writes) != 1 || writes[0] != 2 {
		t.Fatalf("the rig's writes = %v, want the takeover's alone", writes)
	}
}

func TestAHolderWhoseKeyWasReleasedSinceLeavesTheNextHolderAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ends   func(s *server, w http.ResponseWriter, r *http.Request, write rigWrite)
		status int
	}{
		{"it_commits_its_write", func(s *server, w http.ResponseWriter, r *http.Request, write rigWrite) {
			if err := write(r.Context(), nil); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			answerRun(1, w, r)
		}, http.StatusConflict},
		{"it_says_that_it_lost_its_key", func(s *server, w http.ResponseWriter, r *http.Request, _ rigWrite) {
			s.writeHandlerError(w, r, errRequestKeyTakenOver)
		}, http.StatusConflict},
		{"it_answers_a_refusal_of_its_own", func(_ *server, w http.ResponseWriter, _ *http.Request, _ rigWrite) {
			WriteJSON(w, http.StatusBadRequest, errorBody{Code: "OF_THE_OLD_HOLDER", Error: "the old holder refuses"})
		}, http.StatusBadRequest},
		{"it_fails", func(s *server, w http.ResponseWriter, r *http.Request, _ rigWrite) {
			s.writeHandlerError(w, r, errors.New("the old holder fails"))
		}, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "released-since"
			oldRuns, newHolds := make(chan struct{}), make(chan struct{})
			endOld, letOldEnd := heldUntilReleased(t)
			commitNew, letNewCommit := heldUntilReleased(t)
			rig := newWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
				s := &server{}
				var err error
				switch run {
				case 1:
					close(oldRuns)
					<-endOld
					tc.ends(s, w, r, write)
					return
				case 2:
					err = errors.New("the repeat fails before it writes")
				case 3:
					err = write(r.Context(), func() {
						close(newHolds)
						<-commitNew
					})
				default:
					err = write(r.Context(), nil)
				}
				if err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				answerRun(run, w, r)
			})
			rig.server.requestKeyRenewal = pastTheRun
			send := func() <-chan *httptest.ResponseRecorder {
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- rig.send(t, "a", nil, "alice", key) }()
				return answered
			}

			old := send()
			testwait.Receive(t, "the old holder to run", oldRuns)
			seedExec(t, rig.database, "lapse the old holder's lease", `update request_keys set leased_at = now() - interval '2 minutes'`)
			if repeat := awaitResponse(t, send()); repeat.Code != http.StatusInternalServerError {
				t.Fatalf("the repeat that fails: HTTP %d %s, want 500", repeat.Code, repeat.Body)
			}
			if rows := countRequestKeys(t, rig.database); rows != 0 {
				t.Fatalf("the failed repeat left %d key rows, want its key released", rows)
			}
			next := send()
			testwait.Receive(t, "the next holder to hold its write", newHolds)
			letOldEnd()
			if ended := awaitResponse(t, old); ended.Code != tc.status {
				t.Errorf("the old holder: HTTP %d %s, want %d", ended.Code, ended.Body, tc.status)
			}
			beside := awaitResponse(t, send())
			if code, _ := refusalOf(t, beside); beside.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight {
				t.Errorf("a repeat beside the next holder: HTTP %d %s, want 409 %s", beside.Code, beside.Body, contracts.IdempotencyKeyInFlight)
			}
			letNewCommit()
			landed := awaitResponse(t, next)
			if landed.Code != http.StatusCreated || !strings.Contains(landed.Body.String(), `"run":3`) {
				t.Errorf("the next holder: HTTP %d %s, want 201 of run 3", landed.Code, landed.Body)
			}
			again := awaitResponse(t, send())
			if again.Code != http.StatusCreated || !replayed(again) || !bytes.Equal(again.Body.Bytes(), landed.Body.Bytes()) {
				t.Errorf("a later repeat: HTTP %d %s (replayed=%t), want the next holder's answer replayed", again.Code, again.Body, replayed(again))
			}
			if writes := rig.writes(t); !slices.Equal(writes, []int32{3}) {
				t.Errorf("the rig's writes = %v, want the next holder's alone", writes)
			}
		})
	}
}

func TestAnAnswerThatTheKeyWasLostIsNeverKept(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			(&server{}).writeHandlerError(w, r, errRequestKeyTakenOver)
			return
		}
		answerRun(run, w, r)
	})
	if first := rig.send(t, "a", nil, "alice", "said-lost"); first.Code != http.StatusConflict {
		t.Fatalf("the run that says its key was lost: HTTP %d %s, want 409", first.Code, first.Body)
	}
	again := rig.send(t, "a", nil, "alice", "said-lost")
	if again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2 {
		t.Fatalf("a repeat: HTTP %d %s (replayed=%t) after %d runs, want the request run again", again.Code, again.Body, replayed(again), rig.runs.Load())
	}
}

func TestAWriteDetachedPastTheAnswerCommits(t *testing.T) {
	t.Parallel()
	answeredSignal := make(chan struct{})
	detached := make(chan error, 1)
	rig := newWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
		ctx := context.WithoutCancel(r.Context())
		go func() {
			select {
			case <-answeredSignal:
			case <-t.Context().Done():
				return
			}
			detached <- write(ctx, nil)
		}()
		answerRun(run, w, r)
	})
	if first := rig.send(t, "a", nil, "alice", "detached"); first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d", first.Code)
	}
	close(answeredSignal)
	if err := testwait.Receive(t, "the detached write after the answer to finish", detached); err != nil {
		t.Fatalf("the detached write after the answer = %v, want it committed", err)
	}
	if writes := rig.writes(t); len(writes) != 1 {
		t.Fatalf("the rig's writes = %v, want the detached one", writes)
	}
}

func TestRealWritesAreMarkedCommittedAndNeverRunTwice(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "KEYS", "Keyed writes")
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	for name, write := range map[string]struct {
		target string
		body   any
		rows   string
	}{
		"an ask":   {"/api/v1/issues/" + issue + "/asks", map[string]any{"question": "Which region?"}, `select count(*) from asks where question = 'Which region?'`},
		"an issue": {"/api/v1/issues", map[string]any{"project": "KEYS", "title": "Made once"}, `select count(*) from issues where title = 'Made once'`},
	} {
		t.Run(name, func(t *testing.T) {
			key := "lost-" + strings.ReplaceAll(name, " ", "-")
			if first := keyedRequest(t, handler, http.MethodPost, write.target, write.body, "alice", key); first.Code != http.StatusCreated {
				t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
			}
			if !committedAt(t, database, key) {
				t.Fatal("the write committed, and its key is not marked committed")
			}
			loseAnswer(t, database, key)
			again := keyedRequest(t, handler, http.MethodPost, write.target, write.body, "alice", key)
			if code, _ := refusalOf(t, again); again.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
				t.Fatalf("a repeat after the lost answer: status=%d body=%s, want 409 %s", again.Code, again.Body.String(), contracts.IdempotencyKeyCommitted)
			}
			if rows := count(write.rows); rows != 1 {
				t.Fatalf("the write was made %d times, want once", rows)
			}
		})
	}
	specced := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "KEYS", "title": "Specced", "spec": "before\n",
	}, "alice")
	artifactID := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, specced).PrimaryArtifactID
	edit := keyedRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
		map[string]any{"ops": []map[string]any{{"op": "replace", "find": "before", "with": "after"}}}, "alice", "edit-1")
	if edit.Code != http.StatusOK {
		t.Fatalf("edit: status=%d body=%s", edit.Code, edit.Body.String())
	}
	if !committedAt(t, database, "edit-1") {
		t.Fatal("the document edit committed, and its key is not marked committed")
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerPastTheKeptSizeReplaysItsStatusAlone(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("x", keyedAnswerKept+10)
	rig := newKeyedRig(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, large[:keyedAnswerKept/2])
		_, _ = io.WriteString(w, large[keyedAnswerKept/2:])
	})
	first := rig.send(t, "a", nil, "alice", "large")
	if first.Code != http.StatusCreated || first.Body.String() != large {
		t.Fatalf("first: status=%d, %d bytes, want 201 with all %d", first.Code, first.Body.Len(), len(large))
	}
	again := rig.send(t, "a", nil, "alice", "large")
	if code, text := refusalOf(t, again); again.Code != http.StatusCreated || !replayed(again) ||
		code != contracts.IdempotencyAnswerNotKept || !strings.Contains(text, "answered 201") {
		t.Fatalf("repeat: status=%d replayed=%v code=%s error=%q, want 201 %s", again.Code, replayed(again), code, text, contracts.IdempotencyAnswerNotKept)
	}
	if runs := rig.runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

func TestAMultipartRetryUnderANewBoundaryIsARepeat(t *testing.T) {
	t.Parallel()
	rig := newKeyedRigAt(t, "/api/v1/issues/{key}/artifacts", func(run int32, w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the body: %v", err)
		}
		WriteJSON(w, http.StatusCreated, map[string]any{"run": run, "bytes": len(data)})
	})
	content := bytes.Repeat([]byte("0123456789abcdef"), (keyedBodyInMemory/16)*2)
	upload := func(boundary string, file []byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.SetBoundary(boundary); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteField("name", "notes.bin"); err != nil {
			t.Fatal(err)
		}
		part, err := writer.CreateFormFile("file", "notes.bin")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(file)
		_ = writer.Close()
		size := body.Len()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/KEYS-1/artifacts", &body)
		request.Header.Set("Content-Type", writer.FormDataContentType())
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, "upload-1")
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		if response.Code == http.StatusCreated && !replayed(response) && !strings.Contains(response.Body.String(), fmt.Sprintf(`"bytes":%d`, size)) {
			t.Fatalf("the handler read %s, want all %d bytes", response.Body.String(), size)
		}
		return response
	}
	first := upload("first-attempt-boundary", content)
	if first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	if again := upload("second-attempt-boundary-0123456789", content); !replayed(again) || again.Body.String() != first.Body.String() {
		t.Fatalf("a retry under a new boundary: status=%d replayed=%v body=%s, want the first answer", again.Code, replayed(again), again.Body.String())
	}
	other := append(bytes.Clone(content), '!')
	if changed := upload("third", other); changed.Code != http.StatusUnprocessableEntity {
		t.Fatalf("another file under the key: status=%d body=%s, want 422", changed.Code, changed.Body.String())
	}
	if runs := rig.runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

func TestBoundaryMaskFindsABoundaryAcrossWrites(t *testing.T) {
	t.Parallel()
	body := "--BOUNDARY\r\nfield\r\n--BOUNDARY--\r\n"
	want := strings.ReplaceAll(body, "BOUNDARY", string(maskedBoundary))
	for size := 1; size <= len(body); size++ {
		var out bytes.Buffer
		mask := &boundaryMask{w: &out, boundary: []byte("BOUNDARY")}
		for at := 0; at < len(body); at += size {
			_, _ = mask.Write([]byte(body[at:min(at+size, len(body))]))
		}
		mask.flush()
		if out.String() != want {
			t.Fatalf("writes of %d bytes masked %q, want %q", size, out.String(), want)
		}
	}
}

func unionProbe(route apiRoute, extra map[string]any) (body, member, arm string, union bool) {
	switch route.Body.Kind {
	case bodyStateUnion:
		member = "state"
	case bodyKindUnion:
		member = "kind"
	default:
		return "", "", "", false
	}
	gated := map[string]bool{}
	for _, rule := range route.Authorities {
		if rule.Where.In == partBody && rule.Where.Name == member {
			gated[rule.Value] = true
		}
	}
	arms := slices.Sorted(maps.Keys(route.Body.Arms))
	arm = arms[0]
	for _, name := range arms {
		if !gated[name] {
			arm = name
			break
		}
	}
	members := map[string]any{}
	written, err := json.Marshal(route.Body.Arms[arm])
	if err == nil {
		err = json.Unmarshal(written, &members)
	}
	if err != nil {
		panic(fmt.Sprintf("%s %s: the arm %s writes no JSON object: %v", route.Method, route.Pattern, arm, err))
	}
	members[member] = arm
	for name, value := range extra {
		members[name] = value
	}
	encoded, err := json.Marshal(members)
	if err != nil {
		panic(fmt.Sprintf("%s %s: encode the arm %s: %v", route.Method, route.Pattern, arm, err))
	}
	return string(encoded), member, arm, true
}

func TestACommentPostedAgainUnderItsKeyLandsOnce(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "KEYS", "Keyed comments")
	post := func() *httptest.ResponseRecorder {
		t.Helper()
		return keyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Looks right to me."}, "alice", "comment-press-1")
	}
	first, again := post(), post()
	if first.Code != http.StatusCreated || again.Code != http.StatusCreated || !replayed(again) {
		t.Fatalf("first=%d repeat=%d replayed=%v, want 201 and its replay", first.Code, again.Code, replayed(again))
	}
	if decodeBody[model.Comment](t, first).ID != decodeBody[model.Comment](t, again).ID {
		t.Fatalf("the repeat answered another comment: %s vs %s", first.Body.String(), again.Body.String())
	}
	var comments int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from comments where issue_key = $1 and body = 'Looks right to me.'`, issue).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if comments != 1 {
		t.Fatalf("the issue holds %d comments, want one", comments)
	}
}

func requestDigestOf(t *testing.T, request *http.Request, pattern string) string {
	t.Helper()
	digest := sha256.New()
	limit := jsonBodyLimit.Bytes
	if declaration, declared := declaredRoute(request.Method + " " + pattern); declared {
		limit = declaration.bodyLimit().Bytes
	}
	writeRequestFields(digest, request, request.Method, pattern, PatternWildcards(pattern))
	body, err := readKeyedBody(request.Body, digest, request.Header.Get("Content-Type"), limit)
	defer body.close()
	if err != nil {
		t.Fatalf("read the request's body: %v", err)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

type heldKey struct {
	login, key string
	request    *http.Request
	pattern    string
	leasedAgo  time.Duration
	status     *int
	recovery   any
}

func holdRequestKey(t *testing.T, database *store.Store, held heldKey) {
	t.Helper()
	var recovery []byte
	if held.recovery != nil {
		encoded, err := json.Marshal(held.recovery)
		if err != nil {
			t.Fatal(err)
		}
		recovery = encoded
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, response, recovery)
		values ($1, $2, $3, $4, $5,
		        case when $7::int is null then now() - make_interval(secs => $6) end,
		        $7, case when $7::int is null then null else ''::bytea end, $8)
	`, held.login, held.key, requestDigestOf(t, held.request, held.pattern), held.request.Method, held.request.URL.Path,
		held.leasedAgo.Seconds(), held.status, recovery); err != nil {
		t.Fatalf("hold the key %s: %v", held.key, err)
	}
}

func jsonRequest(t *testing.T, method, target string, body any, pathValues map[string]string) *http.Request {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	for name, value := range pathValues {
		request.SetPathValue(name, value)
	}
	return request
}

func TestAKeyedCloseCanRetryAfterDiscoveryAndAnUnreadableCheck(t *testing.T) {
	t.Parallel()
	for _, unavailable := range []bool{true, false} {
		t.Run(fmt.Sprintf("GitHub unavailable %t", unavailable), func(t *testing.T) {
			t.Parallel()
			checks := newCheckRunsFake()
			standIn := newReadThroughStandInWithChecks(t, checks.serve, closeCheckRepo)
			handler, database, served := standIn.process(t, nil)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Retry a refused close after head discovery").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("manual", ciCheckOrdinary)+"\n"+ciCheckBlock("job", ciCheckKept))
			closeCheckStoredMerge(t, database, issue)
			closeCheckResult(t, handler, issue, "manual", "pass", headCommit)
			standIn.fake.answers(openPullAt(91, issue))
			forgetCommitPullReads(t, served)
			const heldHead = `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`
			if got := countRows(t, database, heldHead, closeCheckRepo, issue); got != 0 {
				t.Fatalf("the new head was already stored before the close")
			}

			close := keyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
			const key = "retry-close-after-discovery"
			passed := completedRun(91, ciCheckRun, "success")
			if unavailable {
				checks.failWith(http.StatusBadGateway)
			} else {
				checks.set(headCommit, passed)
			}
			closeCheckRefusal(t, close(key), http.StatusServiceUnavailable, closeCheckUnreadable, "job (unknown, read_failed)")
			closeCheckStatus(t, database, issue, "triage", false)
			if got := countRows(t, database, heldHead, closeCheckRepo, issue); got != 1 {
				t.Fatalf("refused close stored %d discovered heads, want one", got)
			}
			if !unavailable {
				if asked := ciReadWholeSHA(t, database, closeCheckRepo, 91); asked != headCommit {
					t.Fatalf("refused close asked for a whole read of %q, want %s", asked, headCommit)
				}
			}
			if got := countRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 0 {
				t.Fatalf("discovery marked %d close keys committed, want none", got)
			}
			if !unavailable {
				seedExec(t, database, "no whole-read request", `update pull_request_heads set ci_read_whole_sha = null where repo = $1 and number = 91`, closeCheckRepo)
				preview := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(issue), map[string]any{"status": "done", "dry_run": true}, "alice")
				closeCheckRefusal(t, preview, http.StatusServiceUnavailable, closeCheckUnreadable, "job (unknown, read_failed)")
				if asked := ciReadWholeSHA(t, database, closeCheckRepo, 91); asked != "" {
					t.Fatalf("the dry run asked for a whole read of %q, want none", asked)
				}
			}

			checks.failWith(0)
			checks.set(headCommit, passed)
			deliverListenerCIRuns(t, standIn.records, closeCheckRepo, 91, headCommit, []map[string]any{passed})
			requireTaken(t, "retry the close under the same key", close(key), http.StatusOK)
			closeCheckStatus(t, database, issue, "done", true)
			requireTaken(t, "replay the successful close under the same key", close(key), http.StatusOK)
			if got := countRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 1 {
				t.Errorf("the successful close marked %d keys committed, want one", got)
			}
		})
	}
}

func TestAReadErrorAfterCIDiscoveryKeepsTheRefresh(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"results", "close preflight", "keyed close"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			checks := newCheckRunsFake()
			standIn := newReadThroughStandInWithChecks(t, checks.serve, closeCheckRepo)
			handler, database, served := standIn.process(t, nil)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Keep the refresh after an answer error").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("manual", ciCheckOrdinary)+"\n"+ciCheckBlock("job", ciCheckKept))
			closeCheckStoredMerge(t, database, issue)
			closeCheckResult(t, handler, issue, "manual", "pass", headCommit)
			seedExec(t, database, "an earlier result stamp", `
				update check_results set check_version = check_version - 1, check_sha256 = repeat('0', 64)
				where issue_key = $1 and check_block_id = 'manual'
			`, issue)
			standIn.fake.answers(openPullAt(91, issue))
			forgetCommitPullReads(t, served)
			checks.set(headCommit, completedRun(91, ciCheckRun, "success"))
			fault := &failingStatement{marker: "select text from document_block_history where artifact_id = $1 and block_id = $2 and version = $3"}
			served.deps.Store = storetest.TracedStore(t, database, fault)
			ctx := t.Context()
			switch route {
			case "results":
				_, _, err := served.readIssueChecks(ctx, issue, noCommitNamed, false, nil, nil)
				if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "read recorded text of block") {
					t.Fatalf("results read returned %v, want the original block-text query error", err)
				}
			case "close preflight":
				read, err := served.readCloseChecks(ctx, issue, nil, false)
				if err != nil || read == nil || !errors.Is(read.refusal, context.Canceled) ||
					!strings.Contains(read.refusal.Error(), "read recorded text of block") {
					t.Fatalf("close preflight returned %+v, %v, want the original block-text query error", read, err)
				}
			case "keyed close":
				const key = "close-after-answer-error"
				close := keyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
				closeCheckRefusal(t, close(key), http.StatusInternalServerError, "INTERNAL")
				if got := countRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 0 {
					t.Fatalf("the failed close marked %d action keys committed, want none", got)
				}
			}
			if fault.failed.Load() == 0 {
				t.Fatal("the read never reached the failing check-word query")
			}
			if asked := ciReadWholeSHA(t, database, closeCheckRepo, 91); asked != headCommit {
				t.Errorf("the answer error left a whole-read request for %q, want %s", asked, headCommit)
			}
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestAKeyedCloseReplaysAConflict(t *testing.T) {
	t.Parallel()
	t.Run("checks not passing", func(t *testing.T) {
		handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
		issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Retry once a check passes").Key
		closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary)+"\n"+ciCheckBlock("manual", ciCheckOrdinary))
		closeCheckStoredMerge(t, database, issue)
		closeCheckResult(t, handler, issue, "manual", "pass", headCommit)
		fake.answers(openPullAt(91, issue))
		forgetCommitPullReads(t, served)
		close := keyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
		const key = "retry-close-after-check-conflict"
		closeCheckRefusal(t, close(key), http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
		closeCheckStatus(t, database, issue, "triage", false)
		if got := countRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`, closeCheckRepo, issue); got != 1 {
			t.Fatalf("conflict stored %d discovered heads, want one", got)
		}
		if got := countRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 0 {
			t.Errorf("discovery marked %d request keys committed before the conflict, want none", got)
		}
		closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
		closeCheckRefusal(t, close(key), http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
		requireTaken(t, "new close after recording the check", close(key+"-new"), http.StatusOK)
		closeCheckStatus(t, database, issue, "done", true)
	})
	t.Run("basis changed", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{})
		issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Retry once linked work is saved").Key
		closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
		writePullRequestHeads(t, database, pullRequestHead{repo: "acme/gadgets", number: 5, state: "merged", mergedAt: &mergedHeadsAt})
		const url = "https://github.com/acme/gadgets/pull/5"
		close := keyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"status": "done", "external_links": []map[string]string{{"url": url}},
		})
		const key = "retry-close-after-basis-conflict"
		closeCheckRefusal(t, close(key), http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
		closeCheckStatus(t, database, issue, "triage", false)
		linkPullRequests(t, handler, issue, url)
		closeCheckRefusal(t, close(key), http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
		closeCheckRefusal(t, close(key+"-new"), http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
		closeCheckStatus(t, database, issue, "triage", false)
	})
}
