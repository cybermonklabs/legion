package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keyedRequest sends body to target as login (as no caller when login is empty), under key when
// key is not empty, as the dashboard sends a write.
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

// keyedRig is one write route behind the keyed layer, as register mounts every route it keys
// (keyedMethod), whose handler counts its runs and answers as the test says.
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

// newKeyedRigAt is a keyedRig mounted at pattern, so a route the layer treats as its own - an
// upload's larger body limit - can be driven too. The route carries what a /api/v1 route at
// pattern carries (v1Route), with no replay.
func newKeyedRigAt(t *testing.T, pattern string, answer func(run int32, w http.ResponseWriter, r *http.Request)) *keyedRig {
	t.Helper()
	return newKeyedRigWith(t, testServerOptions{}, pattern, answer)
}

// newKeyedRigWith builds the rig with server options, such as a clock the test drives.
func newKeyedRigWith(t *testing.T, options testServerOptions, pattern string, answer func(run int32, w http.ResponseWriter, r *http.Request)) *keyedRig {
	t.Helper()
	_, database, _, served := newRegisteredTestServer(t, options)
	rig := &keyedRig{database: database, server: served}
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" "+pattern, routeContext(served.keyedWrites(
		v1Route(served, routeDecl{Method: http.MethodPost, Pattern: pattern}, nil),
		func(w http.ResponseWriter, r *http.Request) { answer(rig.runs.Add(1), w, r) },
	)))
	rig.handler = mux
	return rig
}

// send posts body to thing's writes as login under key.
func (rig *keyedRig) send(t *testing.T, thing string, body any, login, key string) *httptest.ResponseRecorder {
	t.Helper()
	return keyedRequest(t, rig.handler, http.MethodPost, "/test/"+thing+"/writes", body, login, key)
}

// rows counts the request_keys rows.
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

// answerRun answers 201 with the run's number, so a replay can be told from a second run.
func answerRun(run int32, w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusCreated, map[string]int32{"run": run})
}

func replayed(response *httptest.ResponseRecorder) bool {
	return response.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"
}

// refusalOf reads a refusal's code and text.
func refusalOf(t *testing.T, response *httptest.ResponseRecorder) (code, text string) {
	t.Helper()
	refusal := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	return refusal.Code, refusal.Error
}

// heldUntilReleased is a channel a held handler waits on, and its one release, which the test's
// cleanup runs too, so a test that fails while a handler waits never leaves it waiting. A server
// built after the release was made waits out its background work in a cleanup that runs before
// the release's own, so that wait runs the test's releases first (releaseHeld).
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

// heldReleases is every release heldUntilReleased handed a test that has not yet ended, by test.
var heldReleases = struct {
	sync.Mutex
	byTest map[testing.TB][]func()
}{byTest: map[testing.TB][]func(){}}

// releaseHeld runs every release heldUntilReleased handed t. A cleanup calls it once the test is
// over, when each release would run at the latest anyway.
func releaseHeld(t testing.TB) {
	heldReleases.Lock()
	releases := heldReleases.byTest[t]
	heldReleases.Unlock()
	for _, release := range releases {
		release()
	}
}

// INFRA-258. A repeat under a key - a retry after a lost answer, a double press - is answered the
// first request's stored status and body, marked replayed, and the handler runs once. A key sent
// as a structured-field string is the same key as its bare form.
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

// A key names one request. Reused for another body, path value or query, it is refused 422,
// naming the request that used it, and nothing runs or is written.
func TestAKeyReusedForAnotherRequestIsRefused(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	if first := rig.send(t, "a", map[string]any{"n": 1}, "alice", "reused"); first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	before := databaseFingerprint(t, rig.database)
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
			if response.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused ||
				!strings.Contains(text, "POST /test/a/writes") || !strings.Contains(text, "this request was not run") {
				t.Fatalf("status=%d code=%s error=%q, want 422 %s naming POST /test/a/writes", response.Code, code, text, contracts.IdempotencyKeyReused)
			}
		})
	}
	assertUnchanged(t, "a reused key", before, databaseFingerprint(t, rig.database))
	if runs := rig.runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

// A repeat while the first request still runs is 409 KEY_IN_FLIGHT with Retry-After: 1, which a
// client asks again after; once the first has answered, the repeat is that answer.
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

// Many attempts under one key at once: one runs, and every other is told it is in flight or, once
// the one has answered, given its answer. Hold the first run until the other attempts answer
// so they all encounter the same in-flight key.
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

// An answer that says nothing of whether the write can succeed - a 5xx - or only that this
// attempt was not heard - a 401, 408 or 429 - is not stored: the next attempt runs again, and the
// key is free. Any other 4xx is the request's verdict and is replayed.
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
	// A handler that writes nothing answers 200 with an empty body, and that is what is replayed.
	rig := newKeyedRig(t, func(int32, http.ResponseWriter, *http.Request) {})
	rig.send(t, "a", nil, "alice", "k")
	if again := rig.send(t, "a", nil, "alice", "k"); again.Code != http.StatusOK || !replayed(again) || again.Body.Len() != 0 || rig.runs.Load() != 1 {
		t.Fatalf("a repeat of an empty answer: status=%d body=%q runs=%d", again.Code, again.Body.String(), rig.runs.Load())
	}
}

// TestTheKeyedLayerKeeps503CheckStatesUnsettledAndReleasesAnyOther503: the keyed layer stores a
// handler's 503 CHECK_STATES_UNSETTLED under the request's Idempotency-Key, so a repeat under that
// key is answered it again, replayed, and the handler runs once; a 503 of any other code, from a
// handler that has not called keepKeyedFailure, releases the key, and the repeat runs the handler
// again. The layer keeps the rule of a release whose test handoff refuses with it, which the
// clients' rule mirrors (retriesUnderKey).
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

// A handler that panics answers nothing worth keeping: its key is released, and the next attempt
// runs the request again.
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

// A key belongs to the login that sent it. Another person's identical request under the same key
// is another request; the same person under another casing of the identity header is the same
// person; the shared agent token's keys are its own. A CI job's results token names its result
// entry's person, who sent nothing: its keys are its run's, the repository and the check run of
// its job, so two runs or two legs of one entry never replay each other's writes.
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

// A key is kept IdempotencyKeyTTL. The sweep deletes an older one, and a repeat that finds one the
// sweep has not reached yet treats the key as unused: the request runs again.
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

// A write without a key runs as it always did, every time, and leaves no key behind.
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

// Every answer to a keyed request names its key back - run, replayed, refused 422, refused 409, a
// 5xx the key does not keep, a 204 with no body and an answer past the kept size, written through
// as it comes and replayed as its status alone - so a client can tell a Dispatch that judged the
// key from one that ignored the header, retries a 5xx under its key only against the first, and
// reads a 2xx that names no key back, or another, as no answer of Dispatch's to its write.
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
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "slow", nil, "alice", "echo-3") }()
	testwait.Receive(t, "the held keyed handler to run", running)
	names("a key in flight", rig.send(t, "slow", nil, "alice", "echo-3"), http.StatusConflict, "echo-3")
	releaseOnce()
	names("the slow run", awaitResponse(t, answered), http.StatusCreated, "echo-3")
}

// A header that is not a key is refused before anything runs; a key of every allowed class, of
// the longest length, bare or quoted, is taken.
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

// A holder whose lease lapsed - its process presumed dead - loses its key to the first repeat past
// the lease, which runs the request. The old holder, only slow, still answers its own client, but
// writes nothing to the key: the repeat's answer is the one replayed.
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
	// The lease is aged by the test, so a renewal must not race the takeover.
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

// rigWrite writes one row of keyed_rig_writes for run in a transaction of its own, under ctx - the
// request's, so the layer's commit step runs in it - calling held, when set, between the insert and
// the commit.
type rigWrite func(ctx context.Context, held func()) error

// newWritingRig is a keyedRig whose handler can write to the database as a route does: write is
// one insert and commit, under the context the handler is given.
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

// writes is every run keyed_rig_writes holds a row of, in order.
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

// loseAnswer leaves key's row as a process that died after its request committed, and before the
// request's answer was kept, leaves it: in flight, its lease long lapsed.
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

// committedAt says whether key's row is marked committed.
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

// INFRA-258. A request committed its write, and its process died before the answer was kept. A
// repeat past the lease must not run the write again: the key was marked committed in the write's
// own transaction, and the repeat is answered 409 KEY_COMMITTED, naming the key, with no
// Retry-After, since asking again changes nothing.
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

// A transaction that only read wrote nothing, so it marks nothing: a request whose process died
// after it is run again by the repeat past the lease.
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

// A handler that committed its write and then failed - a 5xx - releases its key with the mark kept,
// so the next attempt is answered KEY_COMMITTED at once rather than making the write twice.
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

// A holder that was only slow - its lease lapsed while it held its write open - loses its key to
// the repeat past the lease, which runs the request and commits its write. The slow holder's commit
// is then refused and its write rolls back, so the request is written once.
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
	// The lease is aged by the test, so a renewal must not race the takeover.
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
	if err := testwait.Receive(t, "the old holder's commit result", slow); err != errRequestKeyTakenOver {
		t.Fatalf("the slow holder's commit = %v, want %v", err, errRequestKeyTakenOver)
	}
	if first := awaitResponse(t, answered); first.Code != http.StatusConflict {
		t.Fatalf("the slow holder's answer: status=%d body=%s, want 409", first.Code, first.Body.String())
	}
	if writes := rig.writes(t); len(writes) != 1 || writes[0] != 2 {
		t.Fatalf("the rig's writes = %v, want the takeover's alone", writes)
	}
}

// The commit step belongs to the handler: a write the handler detached - a broadcast's
// recipients' deliveries - that commits after the answer is not the request's, and commits as it
// would with no key.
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

// The generic case on real routes: an ask and an issue are made once even when the answer is lost
// after their write committed - the repeat is KEY_COMMITTED - and a document edit, whose write goes
// through the document service, is marked committed in its own transaction the same way.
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

// An answer past what a key keeps is answered in full the first time, and replayed as its status
// with a body saying it was not kept.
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

// A client mints a multipart body's boundary afresh for every attempt, so a retry of one upload
// under its key is a repeat whatever its boundary; a different file is another request. A body past
// what the layer holds in memory reaches the handler whole. It runs on an upload route, whose body
// is the largest the layer reads past a JSON body's megabyte (routeBody; a handoff write reads
// handoffRequestLimit).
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

// boundaryMask replaces every boundary however the body is cut into writes.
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

// Every POST and PATCH route takes a key, and so does every PUT and DELETE route the rules of
// /api/v2 bind (keyedMethod, apiRoute.v2Bound): a header that is not a key is refused on each of
// them before its handler runs, and ignored by a PUT and a DELETE of /api/v1 and of the INFRA-979
// tree, which no rule of /api/v2 binds. A GET writes nothing and is never wrapped. The table is
// read without its test hooks. A route whose body is a union is sent a body its decoder reads
// (unionProbe): the decoder refuses one naming no arm before the keyed layer judges the key, the
// order in which a refused body claims no key, so `{}` would never reach the layer this holds.
func TestEveryKeyedRouteTakesAKeyAndNoOtherJudgesOne(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet {
			continue
		}
		body := "{}"
		probe, member, arm, union := unionProbe(route, nil)
		if union {
			body = probe
		}
		target := route.Pattern
		for _, name := range patternWildcards(route.Pattern) {
			value := "x"
			if union && name == member {
				// A union keyed by a mark's kind reads the kind from the path where it holds one.
				value = arm
			}
			target = strings.Replace(target, "{"+name+"}", value, 1)
			target = strings.Replace(target, "{"+name+"...}", value, 1)
		}
		request := httptest.NewRequest(route.Method, target, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, "not a key")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		refused := strings.Contains(response.Body.String(), `"code":"`+contracts.IdempotencyKeyInvalid+`"`)
		if keyedMethod(route) != refused {
			t.Errorf("%s %s: status=%d body=%.200s, want the key judged only where keyedMethod keys the route",
				route.Method, route.Pattern, response.Code, response.Body.String())
		}
	}
}

// unionProbe is a body the decoder of route's union reads, for a test that must reach what stands
// behind the decoder: the arm of the first state or kind, in the order of the arms' names, that no
// authority rule of the row gates - so a credential that holds no scope meets the route itself
// rather than one arm's scope - written as that arm's type writes its zero value, so every member
// the arm declares, its required ones among them, is there, with the discriminating member naming
// the arm and extra's members over the rest. member is that discriminating member, state or kind,
// and arm its value; union is false, and the rest empty, for a route whose body is no union.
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

// The browser case on a real route: a comment posted again under its key, its first answer lost,
// lands once, and the repeat is answered the comment the first made.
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

// requestDigestOf is the digest keyedWrites judges request by under pattern, so a test can leave
// the row a process that died mid-request leaves.
func requestDigestOf(t *testing.T, request *http.Request, pattern string) string {
	t.Helper()
	digest := sha256.New()
	limit, _ := routeBody(request.Method, pattern)
	writeRequestFields(digest, request, request.Method, pattern, patternWildcards(pattern))
	body, err := readKeyedBody(request.Body, digest, request.Header.Get("Content-Type"), limit)
	defer body.close()
	if err != nil {
		t.Fatalf("read the request's body: %v", err)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// heldKey is a request_keys row as a request left it.
type heldKey struct {
	login, key string
	request    *http.Request
	pattern    string
	leasedAgo  time.Duration
	status     *int
	recovery   any
}

// holdRequestKey writes held's row: in flight when status is nil, leased leasedAgo; answered, its
// lease released, when status is set.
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

// jsonRequest is a JSON request for a digest, its path values set as the mux sets them.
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
	checks.failWith(http.StatusBadGateway)
	closeCheckRefusal(t, close(key), http.StatusServiceUnavailable, closeCheckUnreadable, "job (unknown, read_failed)")
	closeCheckStatus(t, database, issue, "triage", false)
	if got := countRows(t, database, heldHead, closeCheckRepo, issue); got != 1 {
		t.Fatalf("refused close stored %d discovered heads, want one", got)
	}

	checks.failWith(0)
	checks.set(headCommit, completedRun(91, ciCheckRun, "success"))
	requireTaken(t, "retry the close under the same key", close(key), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
	requireTaken(t, "replay the successful close under the same key", close(key), http.StatusOK)
	if got := countRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 1 {
		t.Errorf("the successful close marked %d keys committed, want one", got)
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
