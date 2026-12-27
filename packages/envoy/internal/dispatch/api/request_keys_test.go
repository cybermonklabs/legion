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
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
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
	mux.HandleFunc(http.MethodPost+" "+pattern, served.routeContext(served.keyedWrites(
		v1Route(served, routeDecl{Method: http.MethodPost, Pattern: pattern}, nil),
		func(w http.ResponseWriter, r *http.Request) { answer(rig.runs.Add(1), w, r) },
	)))
	rig.handler = mux
	return rig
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
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "slow", nil, "alice", "echo-3") }()
	testwait.Receive(t, "the held keyed handler to run", running)
	names("a key in flight", rig.send(t, "slow", nil, "alice", "echo-3"), http.StatusConflict, "echo-3")
	releaseOnce()
	names("the slow run", awaitResponse(t, answered), http.StatusCreated, "echo-3")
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

// If this test fails because it is brittle, delete it.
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
	limit, _ := routeBody(request.Method, pattern)
	writeRequestFields(digest, request, request.Method, pattern, patternWildcards(pattern))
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
			fault := &failingStatement{marker: "select text from document_block_texts where artifact_id = $1 and block_id = $2 and version = $3"}
			served.deps.Store = storetest.TracedStore(t, database, fault)
			ctx := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor("alice"))
			switch route {
			case "results":
				_, _, err := served.readIssueChecks(ctx, issue, noCommitNamed, nil, nil)
				if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "read recorded text of block") {
					t.Fatalf("results read returned %v, want the original block-text query error", err)
				}
			case "close preflight":
				read, err := served.readCloseChecks(ctx, issue, nil)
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

func TestACommittedKeyedContentWriteWithholdsItsAnswerAfterAccessIsRevoked(t *testing.T) {
	t.Parallel()
	const reader = "keyed-reader@example.com"
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			issue := rig.issue(t, privateTestProject, "A keyed private conversation", nil)
			for _, resource := range []string{"comments", "messages", "asks"} {
				t.Run(resource, func(t *testing.T) {
					seedMember(t, rig.database, rig.deps, reader, "full", "")
					path := "/api/" + version + "/issues/" + issue + "/" + resource
					body := map[string]any{"body": "A private keyed answer."}
					if resource == "asks" {
						body = map[string]any{"question": "A private keyed question?"}
					}
					key := "revoked-" + version + "-" + resource
					send := func(key string, body any) *httptest.ResponseRecorder {
						request := withPerson(brokerRequest(t, http.MethodPost, path, body, "", ""), reader)
						request.Header.Set(contracts.IdempotencyKeyHeader, key)
						return rig.serve(request)
					}
					first := send(key, body)
					requireTaken(t, "commit the keyed "+resource, first, http.StatusCreated)
					if !committedAt(t, rig.database, key) {
						t.Fatal("the content write has no committed key")
					}
					before := rig.written(t, issue)
					seedMember(t, rig.database, rig.deps, reader, "restricted", brokerTestProject)
					hidden := send(key, body)
					requireTaken(t, "retry after access was revoked", hidden, http.StatusNotFound)
					for _, private := range []string{"A private keyed", decodeBody[struct{ ID string }](t, first).ID} {
						if private != "" && (strings.Contains(hidden.Body.String(), private) || strings.Contains(fmt.Sprint(hidden.Header()), private)) {
							t.Errorf("the refused replay discloses %q: headers=%v body=%s", private, hidden.Header(), hidden.Body)
						}
					}
					wrong := send(key+"-hidden", body)
					requireTaken(t, "refuse a hidden path before claiming another key", wrong, http.StatusNotFound)
					var claimed int
					if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key+"-hidden").Scan(&claimed); err != nil {
						t.Fatal(err)
					}
					if claimed != 0 {
						t.Fatalf("the hidden path claimed %d keys", claimed)
					}
					if after := rig.written(t, issue); after != before {
						t.Fatalf("the refused retries changed rows from %s to %s", before, after)
					}
					seedMember(t, rig.database, rig.deps, reader, "full", "")
					again := send(key, body)
					requireTaken(t, "replay with access restored", again, http.StatusCreated)
					firstValue, _ := json.Marshal(decodeBody[any](t, first))
					againValue, _ := json.Marshal(decodeBody[any](t, again))
					if !replayed(again) || !bytes.Equal(firstValue, againValue) {
						t.Fatalf("the authorized replay changed: first=%s replay=%s headers=%v", first.Body, again.Body, again.Header())
					}
					if after := rig.written(t, issue); after != before {
						t.Fatalf("the authorized replay changed rows from %s to %s", before, after)
					}
				})
			}
		})
	}
}

func TestAKeyedUploadDoesNotReplayAFileNowOwnedByAnotherWriter(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	path := "/api/v1/agents/" + agentSession + "/artifacts"
	const key = "private-upload-replay"
	send := func() *httptest.ResponseRecorder {
		return sendNamedUpload(t, rig.handler, path, key, "notes.txt", "text/plain", []byte("Alice's cached private upload.")).ResponseRecorder
	}
	first := send()
	requireTaken(t, "commit Alice's keyed upload", first, http.StatusCreated)
	upload := decodeBody[artifactUploadResponse](t, first)
	uploadConversationFile(t, rig, "bob", "notes.txt", "Bob's current private upload.")
	seedMember(t, rig.database, rig.deps, "alice", "restricted", "")
	for _, lost := range []bool{false, true} {
		if lost {
			loseAnswer(t, rig.database, key)
		}
		hidden := send()
		requireTaken(t, "retry the upload without current-file access", hidden, http.StatusNotFound)
		for _, private := range []string{upload.Artifact.ID, "notes.txt", "Alice's cached private upload."} {
			if strings.Contains(hidden.Body.String(), private) || strings.Contains(fmt.Sprint(hidden.Header()), private) {
				t.Errorf("the refused upload replay discloses %q: headers=%v body=%s", private, hidden.Header(), hidden.Body)
			}
		}
		var files, versions int
		if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from artifacts where session_id = $1), (select count(*) from artifact_versions where artifact_id = $2)`,
			agentSession, upload.Artifact.ID).Scan(&files, &versions); err != nil {
			t.Fatal(err)
		}
		if files != 1 || versions != 2 {
			t.Fatalf("the retry created another write: files=%d versions=%d, want 1 and 2", files, versions)
		}
	}
	seedMember(t, rig.database, rig.deps, "alice", "full", "")
	again := send()
	requireTaken(t, "recover the upload after access is restored", again, http.StatusCreated)
	recovered := decodeBody[artifactUploadResponse](t, again)
	if !replayed(again) || recovered.Artifact.ID != upload.Artifact.ID || recovered.Version.Number != upload.Version.Number {
		t.Fatalf("the authorized recovery changed identity: %s", again.Body)
	}
}

func TestAKeyedAnswerProjectsAdviceAfterItsReferencedProjectBecomesPrivate(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder})
	visible := rig.issue(t, brokerTestProject, "A visible keyed advice host", nil)
	hidden := rig.issue(t, privateTestProject, "Private cached suggestion title", nil)
	offered := seedAnsweredQuestion(t, rig.handler, rig.database, embedder, hidden,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	refreshTermStats(t, rig.database, brokerTestProject)
	processAllPending(t, rig.database, embedder)
	const key = "project-kept-advice"
	path := "/api/v1/issues/" + visible + "/asks"
	body := map[string]any{"question": crossProjectQuestion}
	first := keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
	requireTaken(t, "commit the keyed question", first, http.StatusCreated)
	suggestions := crossAdvice(t, "the keyed question's related suggestions", first)
	if !slices.Equal(crossProjectItemIDs(suggestions.OtherProjects), []string{offered}) {
		t.Fatalf("the original keyed answer did not contain the visible answered question: %+v", suggestions)
	}
	before := rig.written(t, visible, hidden)
	rig.makePrivate(t)
	send := func(token string) *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPost, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(request)
	}
	allowed := keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
	requireTaken(t, "replay the visible suggestion as its authorized caller", allowed, http.StatusCreated)
	if !bytes.Equal(allowed.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("the authorized cached answer changed: %s", allowed.Body)
	}
	refused := send(scopedToken)
	requireTaken(t, "replay the visible question without suggestion access", refused, http.StatusCreated)
	if !replayed(refused) {
		t.Fatal("the limited retry did not replay")
	}
	for _, private := range []string{hidden, offered, "Private cached suggestion"} {
		if strings.Contains(refused.Body.String(), private) || strings.Contains(fmt.Sprint(refused.Header()), private) {
			t.Errorf("the replay discloses %q: headers=%v body=%s", private, refused.Header(), refused.Body)
		}
	}
	if !strings.Contains(refused.Body.String(), crossProjectQuestion) {
		t.Fatalf("the replay lost its visible source: %s", refused.Body)
	}
	if after := rig.written(t, visible, hidden); after != before {
		t.Fatalf("the replay changed rows from %s to %s", before, after)
	}
}

func TestAKeyedOpenedHitWithholdsItsAnswerAfterSearchAccessIsRevoked(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			issue := rig.issue(t, privateTestProject, "A keyed search result", nil)
			search := seedSearchRecords(t, rig.database, seededSearchRecord{
				callerKind: "user", callerID: "alice",
				filters: `{"projects":["PRIV"],"project_count":1}`,
				kinds:   []string{"issue"}, ids: []string{issue},
			})[0]
			body := map[string]any{"kind": "issue", "id": issue, "rank": 1}
			const key = "revoked-opened-hit"
			first := openHit(t, rig.handler, version, search, "alice", key, body)
			requireTaken(t, "commit a keyed opened hit", first, http.StatusCreated)
			rig.limitCreator(t, brokerTestProject)
			retry := openHit(t, rig.handler, version, search, "alice", key, body)
			requireTaken(t, "retry after search access was revoked", retry, http.StatusNotFound)
			if strings.Contains(retry.Body.String(), issue) || strings.Contains(fmt.Sprint(retry.Header()), issue) {
				t.Fatalf("the retry disclosed its stored hit: headers=%v body=%s", retry.Header(), retry.Body)
			}
			var hits int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from search_opened_hits where search_id = $1`, search).Scan(&hits); err != nil {
				t.Fatal(err)
			}
			if hits != 1 {
				t.Fatalf("retry stored %d hits, want one", hits)
			}
			seedMember(t, rig.database, rig.deps, "alice", "full", "")
			again := openHit(t, rig.handler, version, search, "alice", key, body)
			requireTaken(t, "replay the opened hit with access restored", again, http.StatusCreated)
			if !replayed(again) || !bytes.Equal(first.Body.Bytes(), again.Body.Bytes()) {
				t.Fatalf("the authorized opened-hit replay changed: first=%s again=%s", first.Body, again.Body)
			}
		})
	}
}

// TestAKeyedOpenedHitIsReplayedToThePersonsAgentUntilAProjectIsPrivate: a person's browser and their agents share a
// key's login. While nothing is private, a key answers each of them; once a project is, it answers only the one that searched.
func TestAKeyedOpenedHitIsReplayedToThePersonsAgentUntilAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			issue := rig.issue(t, brokerTestProject, "A public keyed search result", nil)
			search := seedSearchRecords(t, rig.database, seededSearchRecord{
				callerKind: "user", callerID: "alice",
				filters: `{"projects":["BRK"],"project_count":1}`,
				kinds:   []string{"issue"}, ids: []string{issue},
			})[0]
			body := map[string]any{"kind": "issue", "id": issue, "rank": 1}
			const key = "own-opened-hit"
			first := openHit(t, rig.handler, version, search, "alice", key, body)
			requireTaken(t, "open the hit as the person who searched", first, http.StatusCreated)
			agent := func(key string, body map[string]any) *httptest.ResponseRecorder {
				request := rig.caller.presenting(t, http.MethodPost, version+"/search-records/"+search+"/opened-hits", scopedToken, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.serve(request)
			}
			for _, private := range []bool{false, true} {
				t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
					if private {
						rig.makePrivate(t)
					}
					requireOpenedHitRefused(t, "the person's agent under its own key", agent(fmt.Sprintf("agent-opened-hit-%t", private), body), apicode.SearchRecordNotYours)
					again := agent(key, body)
					if private {
						requireOpenedHitRefused(t, "the person's agent under the person's key", again, apicode.SearchRecordNotFound)
						if replayed(again) || strings.Contains(again.Body.String(), issue) {
							t.Fatalf("the agent's repeat returned the person's hit: %v %s", again.Header(), again.Body)
						}
					} else if again.Code != http.StatusCreated || !replayed(again) || !bytes.Equal(first.Body.Bytes(), again.Body.Bytes()) {
						t.Fatalf("the agent's repeat answered %d %s, want the first answer %s", again.Code, again.Body, first.Body)
					}
					reused := agent(key, map[string]any{"kind": "issue", "id": issue, "rank": 2})
					if code, text := refusalOf(t, reused); reused.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused || strings.Contains(text, search) == private {
						t.Fatalf("the agent's other request under the person's key: %d %s, want 422 %s that names the first path=%t", reused.Code, reused.Body, contracts.IdempotencyKeyReused, !private)
					}
					own := openHit(t, rig.handler, version, search, "alice", key, body)
					if own.Code != http.StatusCreated || !replayed(own) || !bytes.Equal(first.Body.Bytes(), own.Body.Bytes()) {
						t.Fatalf("the person's own repeat answered %d %s, want the first answer %s", own.Code, own.Body, first.Body)
					}
				})
			}
			requireOpenedHits(t, rig.database, "after the repeats", search, storedOpenedHit{Rank: 1, Kind: "issue", ItemID: issue})
		})
	}
}

func TestAKeyedGoingRequestWithholdsItsAnswerAfterProjectAccessIsRevoked(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v2/going-requests"} {
		t.Run(path, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			body := map[string]any{"words": "A private keyed command-bar question.", "project": privateTestProject}
			const key = "revoked-going-request"
			first := keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
			requireTaken(t, "commit a keyed command-bar request", first, http.StatusCreated)
			id := decodeBody[struct{ ID string }](t, first).ID
			rig.served.detached.Wait()
			rig.limitCreator(t, brokerTestProject)
			retry := keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
			requireTaken(t, "retry after command-bar project access was revoked", retry, http.StatusNotFound)
			for _, private := range []string{id, "A private keyed command-bar question."} {
				if strings.Contains(retry.Body.String(), private) || strings.Contains(fmt.Sprint(retry.Header()), private) {
					t.Fatalf("the retry discloses %q: headers=%v body=%s", private, retry.Header(), retry.Body)
				}
			}
			var requests int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from going_requests where id = $1`, id).Scan(&requests); err != nil {
				t.Fatal(err)
			}
			if requests != 1 {
				t.Fatalf("the keyed retry left %d requests, want one", requests)
			}
			seedMember(t, rig.database, rig.deps, "alice", "full", "")
			again := keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
			requireTaken(t, "replay the command-bar request with access restored", again, http.StatusCreated)
			if !replayed(again) || !bytes.Equal(first.Body.Bytes(), again.Body.Bytes()) {
				t.Fatalf("the authorized command-bar replay changed: first=%s again=%s", first.Body, again.Body)
			}
		})
	}
}

func TestAFinishedKeyedStatusChangeProjectsHiddenChildrenWithoutWritingAgain(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Visible status replay parent", nil)
	child := rig.issue(t, privateTestProject, "Private status replay child", map[string]any{"parent": parent})
	path := "/api/v1/issues/" + parent + "/status-change"
	body := map[string]any{"status": "in_progress"}
	const key = "finished-status-private-child"
	first := keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
	requireTaken(t, "commit the keyed status change", first, http.StatusOK)
	var point []byte
	if err := rig.database.Pool.QueryRow(t.Context(), `select recovery from request_keys where idempotency_key = $1`, key).Scan(&point); err != nil {
		t.Fatal(err)
	}
	var recovered statusChangeRecovery
	if err := json.Unmarshal(point, &recovered); err != nil {
		t.Fatal(err)
	}
	if !recovered.Finished || recovered.Issue == nil {
		t.Fatalf("the status change did not finish: %s", point)
	}
	childRead := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+child, nil))
	entry, err := json.Marshal(answeredStatusChangeEntry(childRead, childRead.LastSeq))
	if err != nil {
		t.Fatal(err)
	}
	seedExec(t, rig.database, "retain the status change's committed child step",
		`insert into request_key_steps (login, idempotency_key, entry) values ('alice', $1, $2)`, key, entry)
	rig.makePrivate(t)
	before := rig.written(t, parent, child)
	request := rig.caller.presenting(t, http.MethodPost, path, scopedToken, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	retry := rig.serve(request)
	requireTaken(t, "replay the visible parent with a hidden child step", retry, http.StatusOK)
	if !replayed(retry) || strings.Contains(retry.Body.String(), child) || strings.Contains(retry.Body.String(), "Private status replay child") {
		t.Fatalf("the finished replay exposed its private step: %s", retry.Body)
	}
	if got := decodeBody[statusChangeAnswer](t, retry); got.Issue.Key != parent {
		t.Fatalf("the replay lost the primary issue: %s", retry.Body)
	}
	rig.limitCreator(t, "")
	hidden := keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
	requireTaken(t, "refuse the same committed replay after primary access is revoked", hidden, http.StatusNotFound)
	if after := rig.written(t, parent, child); after != before {
		t.Fatalf("the finished retries changed rows from %s to %s", before, after)
	}
}

func TestAKeyedRepeatKeepsAMissingSourcesAnswerUntilAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	issue := rig.issue(t, brokerTestProject, "A kept answer whose document is removed", nil)
	documentPath := "/api/v1/issues/" + issue + "/artifacts"
	documentBody := map[string]any{"name": "untouched-kept-document"}
	first := keyedRequest(t, rig.handler, http.MethodPost, documentPath, documentBody, "bob", "removed-source")
	requireTaken(t, "create the empty document under a key", first, http.StatusCreated)
	document := decodeBody[uploadedArtifact](t, first).Artifact
	removedDocument(t, rig.handler, document.ID)
	missingPath := "/api/v1/issues/" + brokerTestProject + "-2147483647/comments"
	missingBody := map[string]any{"body": "Nothing can be written on this missing issue."}
	missing := keyedRequest(t, rig.handler, http.MethodPost, missingPath, missingBody, "bob", "missing-source")
	requireTaken(t, "refuse the missing issue under a key", missing, http.StatusNotFound)
	send := func(path string, body any, key string) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, path, body, "bob", key)
	}
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			if private {
				rig.makePrivate(t)
			}
			before := rig.written(t, issue)
			var documents int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from artifacts`).Scan(&documents); err != nil {
				t.Fatal(err)
			}
			for _, row := range []struct {
				name, path, key string
				body            any
				first           *httptest.ResponseRecorder
			}{
				{"removed", documentPath, "removed-source", documentBody, first},
				{"missing", missingPath, "missing-source", missingBody, missing},
			} {
				t.Run(row.name, func(t *testing.T) {
					again := send(row.path, row.body, row.key)
					if !private {
						keyedReplaySameAnswer(t, row.first, again, []string{"write_recipients"})
						return
					}
					requireTaken(t, "refuse the source that is gone while a project is private", again, http.StatusNotFound)
					if replayed(again) || strings.Contains(again.Body.String(), document.ID) ||
						strings.Contains(again.Body.String(), document.Name) || strings.Contains(fmt.Sprint(again.Header()), document.ID) {
						t.Fatalf("the source that is gone returned a stored answer: %v %s", again.Header(), again.Body)
					}
				})
			}
			t.Run("reused", func(t *testing.T) {
				again := send(documentPath, map[string]any{"name": "another-document"}, "removed-source")
				code, text := refusalOf(t, again)
				if again.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused || strings.Contains(text, documentPath) == private {
					t.Fatalf("another request under the key: %d %s, want 422 %s that names the first path=%t", again.Code, again.Body, contracts.IdempotencyKeyReused, !private)
				}
			})
			if after := rig.written(t, issue); after != before {
				t.Errorf("the repeats changed rows from %s to %s", before, after)
			}
			var after int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from artifacts`).Scan(&after); err != nil || after != documents {
				t.Errorf("the repeats changed the document count from %d to %d: %v", documents, after, err)
			}
		})
	}
}

func TestAKeptAnswerDropsAGoneItemOnlyForACallerWithAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const kept = `{"asks":[{"id":"00000000-0000-4000-8000-000000000498","kind":"ask"}]}`
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
		want   string
	}{
		{"every_row", model.Viewer{Person: "bob", Open: true, Sees: []string{brokerTestProject, privateTestProject}}, kept},
		{"a_hidden_project", model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{brokerTestProject}}, `{"asks":[]}`},
	} {
		t.Run(reader.name, func(t *testing.T) {
			ctx := rig.served.requestContext(withHeldViewer(t.Context(), reader.viewer))
			body, changed, err := rig.served.projectKeyedAnswer(ctx, []byte(kept))
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != reader.want || changed != (reader.want != kept) {
				t.Fatalf("the kept answer is %s, changed=%t, want %s", body, changed, reader.want)
			}
		})
	}
}

type stalledBody struct{ end context.CancelFunc }

// A failed read ends the request's context because net/http does that at the drain's deadline.
func (body stalledBody) Read([]byte) (int, error) {
	body.end()
	return 0, os.ErrDeadlineExceeded
}

func TestAStalledRepeatIsStillJudgedForACallerWithAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	visible := rig.issue(t, brokerTestProject, "Visible target of a held request", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden target of a held request", nil)
	rig.makePrivate(t)
	target := "/api/v1/issues/" + visible + "/artifacts"
	for _, held := range []struct {
		name, path string
		status     int
		code       string
	}{
		{"visible", target, http.StatusConflict, contracts.IdempotencyKeyInFlight},
		{"hidden", "/api/v1/issues/" + hidden + "/artifacts", http.StatusNotFound, "ISSUE_NOT_FOUND"},
	} {
		t.Run(held.name, func(t *testing.T) {
			key := "stalled-" + held.name
			holdKeyInFlight(t, rig.database, "bob", key, held.path, "digest")
			ctx, end := context.WithCancel(t.Context())
			defer end()
			request := httptest.NewRequest(http.MethodPost, target, stalledBody{end}).WithContext(ctx)
			request.Header.Set("Content-Type", "multipart/form-data; boundary=x")
			request.Header.Set("X-Dispatch-User", "bob")
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			code, _ := refusalOf(t, response)
			if response.Code != held.status || code != held.code || strings.Contains(response.Body.String(), hidden) {
				t.Fatalf("the stalled repeat answered %d %s, want %d %s", response.Code, response.Body, held.status, held.code)
			}
			if ctx.Err() == nil {
				t.Fatal("the stalled body did not end the request's context")
			}
			if response.Header().Get("Connection") != "close" {
				t.Errorf("the answer to a stalled body did not close its connection: %v", response.Header())
			}
		})
	}
}

func TestAKeptPartialStatusChangeWithholdsItsTextAndKeepsVisibleWrites(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject, privateTestProject}})
			parent := rig.issue(t, brokerTestProject, "Visible cascade parent", nil)
			sibling := rig.issue(t, brokerTestProject, "Visible cascade child", map[string]any{"parent": parent})
			moved := rig.issue(t, privateTestProject, "Hidden changed child", map[string]any{"parent": parent})
			refused := rig.issue(t, privateTestProject, "Hidden refused child", map[string]any{"parent": parent})
			rig.served.statusChangeAfterStep = func(_ context.Context, step int) {
				if step == 0 {
					seedExec(t, rig.database, "restrict the last child between committed steps",
						`update issues set labels = '{legion}' where key = $1`, refused)
				}
			}
			body := map[string]any{"status": "in_progress", "include_children": true}
			method, path := http.MethodPost, "/api/v1/issues/"+parent+"/status-change"
			if version == "v2" {
				method, path = http.MethodPatch, "/api/v2/issues/"+parent
			}
			const key = "kept-partial-status-change"
			send := func() *httptest.ResponseRecorder {
				request := rig.caller.presenting(t, method, path, scopedToken, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.serve(request)
			}
			first := send()
			requireChildStatusRefusal(t, first, "STATUS_WRITE_NOT_PERMITTED", strings.ToLower(refused)+" stays triage: only a person")
			visible := []string{parent + " in_progress under ", sibling + " in_progress under " + parent}
			if got, want := changedOf(t, first), append(slices.Clone(visible), moved+" in_progress under "+parent); !slices.Equal(got, want) {
				t.Fatalf("the first refusal lists %v, want the committed steps %v", got, want)
			}
			rig.served.statusChangeAfterStep = nil
			rig.makePrivate(t)
			before := rig.written(t, parent, sibling, moved, refused)
			again := send()
			code, text := refusalOf(t, again)
			if again.Code != http.StatusForbidden || code != "STATUS_WRITE_NOT_PERMITTED" || text != keptRefusalWithheld || !replayed(again) ||
				strings.Contains(again.Body.String(), privateTestProject+"-") {
				t.Fatalf("the projected refusal: %d %v %s", again.Code, again.Header(), again.Body)
			}
			if got := changedOf(t, again); !slices.Equal(got, visible) {
				t.Errorf("the replay lists %v, want the still-visible committed steps %v", got, visible)
			}
			inside := keyedRequest(t, rig.handler, method, path, body, "alice", key)
			requireTaken(t, "replay every committed step to its authorized reader", inside, first.Code)
			if !replayed(inside) || !jsonEqual(t, inside.Body.Bytes(), first.Body.String()) {
				t.Errorf("the authorized replay changed %s to %s", first.Body, inside.Body)
			}
			if after := rig.written(t, parent, sibling, moved, refused); after != before {
				t.Errorf("the refused repeats changed %s to %s", before, after)
			}
		})
	}
}

type keyedSourcePlanRead struct {
	store.Queryer
	statement string
	arguments []any
}

func (q *keyedSourcePlanRead) QueryRow(ctx context.Context, statement string, arguments ...any) pgx.Row {
	q.statement, q.arguments = statement, arguments
	return q.Queryer.QueryRow(ctx, statement, arguments...)
}

func TestKeyedSourceLookupsKeepTheirIdentityIndexes(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	requests := rig.served.deps.Store.Pool
	reader := store.WithViewer(t.Context(), store.Viewer{Sees: []string{brokerTestProject, privateTestProject}, Person: "bob", Open: true})
	var current string
	if err := requests.QueryRow(reader, `select current_user::text`).Scan(&current); err != nil || current != store.RequestRole {
		t.Fatalf("the lookups run as %q (%v), want %s", current, err, store.RequestRole)
	}
	for _, relation := range []string{
		"issues", "projects", "messages", "comments", "asks", "broadcasts", "artifacts", "definitions",
		"check_results", "handoffs", "going_requests", "going_runs", "search_records", "agent_sessions",
	} {
		t.Run(relation, func(t *testing.T) {
			id := "00000000-0000-4000-8000-000000000499"
			if relation == "issues" {
				id = "BRK-2147483647"
			} else if relation == "projects" {
				id = brokerTestProject
			} else if relation == "agent_sessions" {
				id = "a-text-session-id"
			}
			query := &keyedSourcePlanRead{Queryer: requests}
			if _, err := keyedSourceExists(reader, query, relation, id); err != nil {
				t.Fatal(err)
			}
			for _, role := range []string{"none", store.RequestRole} {
				plan := explaintest.AnalyzedPlanUnder(t, t.Context(), rig.database.Pool, query.statement, []string{
					everyProjectSettings, "set local enable_seqscan = off", "set local enable_bitmapscan = off",
					"set local max_parallel_workers_per_gather = 0", "set local role " + role,
				}, query.arguments...)
				if scans := explaintest.ScansWithoutIndexCondOf(t, plan, relation); len(scans) != 0 {
					t.Errorf("under role %s the identity lookup reads %s without an index condition: %v\n%s", role, relation, scans, plan)
				}
				if !slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool {
					return scan.Relation == relation && scan.Cond != ""
				}) {
					t.Errorf("under role %s the identity lookup reads no index of %s by its key\n%s", role, relation, plan)
				}
			}
			if relation != "issues" && relation != "projects" && relation != "agent_sessions" {
				visible, err := keyedSourceExists(reader, query, relation, "not-a-uuid")
				if err != nil || visible {
					t.Errorf("a malformed identity is visible=%t, error=%v; want missing without an error", visible, err)
				}
			}
		})
	}
}

func TestAReusedKeyDoesNotDiscloseAHiddenRequestsPath(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	hidden := rig.issue(t, privateTestProject, "Private keyed refusal target", nil)
	visible := rig.issue(t, brokerTestProject, "Public keyed refusal target", nil)
	const key = "hidden-key-reused"
	body := map[string]any{"body": "Private keyed refusal words."}
	first := keyedRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+hidden+"/comments", body, "alice", key)
	requireTaken(t, "commit the private request under its key", first, http.StatusCreated)
	rig.makePrivate(t)
	before := rig.written(t, hidden, visible)
	request := rig.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+visible+"/comments", scopedToken, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	reused := rig.serve(request)
	code, _ := refusalOf(t, reused)
	if reused.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused {
		t.Fatalf("the changed request under a committed key: %d %s", reused.Code, reused.Body)
	}
	for _, private := range []string{hidden, "Private keyed", "/api/v1/issues/" + hidden} {
		if strings.Contains(reused.Body.String(), private) || strings.Contains(fmt.Sprint(reused.Header()), private) {
			t.Fatalf("KEY_REUSED disclosed %q: headers=%v body=%s", private, reused.Header(), reused.Body)
		}
	}
	authorized := keyedRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+hidden+"/comments", body, "alice", key)
	requireTaken(t, "replay the original request as its authorized caller", authorized, http.StatusCreated)
	firstValue, _ := json.Marshal(decodeBody[any](t, first))
	againValue, _ := json.Marshal(decodeBody[any](t, authorized))
	if !replayed(authorized) || !bytes.Equal(firstValue, againValue) {
		t.Fatalf("the authorized replay changed: first=%s replay=%s", first.Body, authorized.Body)
	}
	if after := rig.written(t, hidden, visible); after != before {
		t.Fatalf("the refused reused key or authorized replay changed rows from %s to %s", before, after)
	}
}

func TestAKeyedMetadataWriteKeepsAnAdministratorsNarrowProjectAuthority(t *testing.T) {
	t.Parallel()
	for _, call := range []struct {
		name, method, suffix string
		body                 any
	}{
		{"access", http.MethodPut, "", map[string]any{"owner": accessFull}},
		{"list", http.MethodPut, "/persons/" + accessRestricted, nil},
		{"remove", http.MethodDelete, "/persons/" + accessRestricted, nil},
	} {
		t.Run(call.name, func(t *testing.T) {
			f := newAccessFixture(t, testServerOptions{})
			issue := f.project(t, "VAULT")
			f.makePrivate(t, "VAULT")
			if call.method == http.MethodDelete {
				requireTaken(t, "list the person before the keyed removal",
					f.send(t, http.MethodPut, "/api/v2/projects/VAULT/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
			}
			before := len(f.accessChangers(t, "VAULT"))
			path := "/api/v2/projects/VAULT/access" + call.suffix
			key := "metadata-admin-" + call.name
			first := keyedRequest(t, f.handler, call.method, path, call.body, accessAdmin, key)
			requireTaken(t, "the administrator changes access under a key", first, http.StatusOK)
			if got := decodeBody[model.ProjectAccess](t, first); got.Project != "VAULT" {
				t.Fatalf("the metadata write lost its authorized answer: %s", first.Body)
			}
			var receipt struct {
				Recipients model.WriteRecipients `json:"write_recipients"`
			}
			if err := json.Unmarshal(first.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
			if receipt.Recipients.Known || len(receipt.Recipients.EventIDs) != 0 || len(receipt.Recipients.Items) != 0 {
				t.Fatalf("metadata authority exposed ordinary content receipts: %s", first.Body)
			}
			again := keyedRequest(t, f.handler, call.method, path, call.body, accessAdmin, key)
			requireTaken(t, "the administrator replays the hidden project's metadata write", again, http.StatusOK)
			if !replayed(again) || !bytes.Equal(first.Body.Bytes(), again.Body.Bytes()) {
				t.Fatalf("the authorized metadata replay changed: first=%s replay=%s", first.Body, again.Body)
			}
			if after := len(f.accessChangers(t, "VAULT")); after != before+1 {
				t.Fatalf("the keyed metadata write made %d access changes, want one", after-before)
			}
			for _, target := range []string{"/api/v2/projects/VAULT/artifacts", "/api/v2/issues/" + issue} {
				requireTaken(t, "metadata authority does not reveal ordinary project content",
					f.send(t, http.MethodGet, target, nil, accessAdmin), http.StatusNotFound)
			}
			token := personalTokenOwnedBy(t, f.database, accessAdmin, model.ScopePerson, model.ScopeApprove)
			for _, limitedKey := range []string{key, key + "-unlisted"} {
				request := brokerRequest(t, call.method, path, call.body, "Bearer "+token, "")
				request.Header.Set(contracts.IdempotencyKeyHeader, limitedKey)
				requireTaken(t, "an administrator token still needs the private project in its list",
					serveAnswer(t, f.handler, request), http.StatusNotFound)
			}
			if after := len(f.accessChangers(t, "VAULT")); after != before+1 {
				t.Fatalf("an unlisted administrator credential changed the project: %d access changes", after-before)
			}
			missing := keyedRequest(t, f.handler, call.method,
				"/api/v2/projects/ABSENT/access"+call.suffix, call.body, accessAdmin, key+"-missing")
			requireTaken(t, "metadata authority does not create a missing project", missing, http.StatusNotFound)
			var claims int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key+"-missing").Scan(&claims); err != nil {
				t.Fatal(err)
			}
			if claims != 0 {
				t.Fatalf("the missing metadata target claimed %d keys", claims)
			}
		})
	}
}
<<<<<<< 05a4f6ee

func TestAKeptRefusalIsHeldToItsRoutesCheckAndToItsItems(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			seedMember(t, rig.database, rig.deps, "bob", "full", "")
			served := rig.served
			const pattern = "/test/stored-refusal/writes"
			var (
				runs         atomic.Int32
				allowRefusal atomic.Bool
				refusalCalls atomic.Int32
				successCalls atomic.Int32
				seenStatus   atomic.Int32
				seenBody     atomic.Value
				answerStatus atomic.Int32
			)
			allowRefusal.Store(true)
			answerStatus.Store(http.StatusConflict)
			check := func(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
				if status == http.StatusCreated {
					successCalls.Add(1)
					return true
				}
				refusalCalls.Add(1)
				seenStatus.Store(int32(status))
				seenBody.Store(string(body))
				if allowRefusal.Load() {
					return true
				}
				WriteJSON(w, http.StatusConflict, errorBody{Code: "CONFLICT", Error: "conflict without hidden details"})
				return false
			}
			var route apiRoute
			if version == "v1" {
				route = v1Route(served, routeDecl{Method: http.MethodPost, Pattern: pattern},
					map[string]keyedRoute{http.MethodPost + " " + pattern: {authorizeStoredAnswer: check}})
			} else {
				route = apiRoute{
					routeRow: routeRow{Method: http.MethodPost, Pattern: pattern, AuthorizeStoredAnswer: check},
					Version:  apiV2,
				}
			}
			limit, tooLarge := routeBody(http.MethodPost, pattern)
			route.BodyLimit = routeBodyLimit{limit, tooLarge}
			mux := http.NewServeMux()
			mux.HandleFunc(http.MethodPost+" "+pattern, served.routeContext(served.keyedWrites(route, func(w http.ResponseWriter, r *http.Request) {
				run := runs.Add(1)
				var input struct {
					Items []refusalItem `json:"items"`
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Errorf("decode the test route's body: %v", err)
				}
				if input.Items != nil {
					for _, item := range input.Items {
						noteRefusalItem(r.Context(), item)
					}
					body := fmt.Sprintf(`{"code":"CONFLICT","error":"quotes hidden-item-text run=%d","quoted":["hidden-item-text"]}`, run)
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Content-Length", fmt.Sprint(len(body)))
					w.Header().Set("Retry-After", "7")
					w.WriteHeader(http.StatusConflict)
					_, _ = io.WriteString(w, body)
					return
				}
				if status := int(answerStatus.Load()); status == http.StatusConflict {
					WriteJSON(w, status, errorBody{Code: "CONFLICT", Error: fmt.Sprintf("hidden-commit-abc123 run=%d", run)})
					return
				}
				WriteJSON(w, http.StatusCreated, map[string]int32{"run": run})
			})))

			first := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 1}, "alice", "refusal-key")
			if first.Code != http.StatusConflict || replayed(first) || runs.Load() != 1 || refusalCalls.Load() != 0 {
				t.Fatalf("initial refusal: status=%d replayed=%t runs=%d hook=%d body=%s",
					first.Code, replayed(first), runs.Load(), refusalCalls.Load(), first.Body)
			}
			allowed := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 1}, "alice", "refusal-key")
			if allowed.Code != http.StatusConflict || !replayed(allowed) || !bytes.Equal(allowed.Body.Bytes(), first.Body.Bytes()) ||
				runs.Load() != 1 || refusalCalls.Load() != 1 || successCalls.Load() != 0 ||
				seenStatus.Load() != http.StatusConflict || seenBody.Load() != first.Body.String() {
				t.Fatalf("allowed refusal repeat: status=%d replayed=%t runs=%d refusalCalls=%d successCalls=%d seenStatus=%d body=%s",
					allowed.Code, replayed(allowed), runs.Load(), refusalCalls.Load(), successCalls.Load(), seenStatus.Load(), allowed.Body)
			}
			allowRefusal.Store(false)
			denied := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 1}, "alice", "refusal-key")
			if denied.Code != http.StatusConflict || replayed(denied) || runs.Load() != 1 || refusalCalls.Load() != 2 ||
				strings.Contains(denied.Body.String(), "hidden-commit-abc123") ||
				!strings.Contains(denied.Body.String(), "conflict without hidden details") {
				t.Fatalf("denied refusal repeat: status=%d replayed=%t runs=%d refusalCalls=%d body=%s",
					denied.Code, replayed(denied), runs.Load(), refusalCalls.Load(), denied.Body)
			}
			answerStatus.Store(http.StatusCreated)
			created := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 2}, "alice", "success-key")
			if created.Code != http.StatusCreated || runs.Load() != 2 {
				t.Fatalf("initial success: status=%d runs=%d body=%s", created.Code, runs.Load(), created.Body)
			}
			replayedOK := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 2}, "alice", "success-key")
			if replayedOK.Code != http.StatusCreated || !replayed(replayedOK) || runs.Load() != 2 ||
				successCalls.Load() != 1 || refusalCalls.Load() != 2 {
				t.Fatalf("success repeat: status=%d replayed=%t runs=%d successCalls=%d refusalCalls=%d body=%s",
					replayedOK.Code, replayed(replayedOK), runs.Load(), successCalls.Load(), refusalCalls.Load(), replayedOK.Body)
			}

			allowRefusal.Store(true)
			const hiddenSession, deletedSession = "noted-hidden-session", "noted-deleted-session"
			seedBroadcastSession(t, rig, hiddenSession, privateTestProject)
			seedBroadcastSession(t, rig, deletedSession, brokerTestProject)
			readable := refusalItem{Table: "issues", ID: rig.issue(t, brokerTestProject, "Stays readable", nil)}
			hidden := refusalItem{Table: "issues", ID: rig.issue(t, privateTestProject, "Becomes hidden", nil)}
			rows := []struct {
				name  string
				items []refusalItem
				kept  bool
			}{
				{"no_item", []refusalItem{}, true},
				{"a_readable_item", []refusalItem{readable}, true},
				{"a_readable_project", []refusalItem{{Table: "projects", ID: brokerTestProject}}, true},
				{"a_hidden_item_beside_a_readable_one", []refusalItem{readable, hidden}, false},
				{"a_hidden_session", []refusalItem{{Table: "agent_sessions", ID: hiddenSession}}, false},
				{"a_deleted_item", []refusalItem{{Table: "agent_sessions", ID: deletedSession}}, false},
				{"an_item_of_an_unknown_table", []refusalItem{{Table: "a_table_of_another_build", Kind: "issue", ID: readable.ID}}, false},
				{"an_item_of_no_table", []refusalItem{{ID: readable.ID}}, false},
				{"an_item_of_no_id", []refusalItem{{Table: "issues"}}, false},
			}
			send := func(index int) *httptest.ResponseRecorder {
				return keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"items": rows[index].items}, "bob", fmt.Sprintf("noted-%d", index))
			}
			refused := make([]*httptest.ResponseRecorder, len(rows))
			for index, row := range rows {
				refused[index] = send(index)
				if refused[index].Code != http.StatusConflict || replayed(refused[index]) {
					t.Fatalf("%s: the first write answered %d %s", row.name, refused[index].Code, refused[index].Body)
				}
			}
			ran := runs.Load()
			requireSame := func(t *testing.T, when string, index int) {
				t.Helper()
				again := send(index)
				if again.Code != http.StatusConflict || !replayed(again) || !bytes.Equal(again.Body.Bytes(), refused[index].Body.Bytes()) ||
					again.Header().Get("Content-Length") != refused[index].Header().Get("Content-Length") {
					t.Errorf("%s, the repeat answered %d %v %s, want the first answer %s", when, again.Code, again.Header(), again.Body, refused[index].Body)
				}
				for name := range again.Header() {
					if strings.HasPrefix(name, storedSuccessorValue) {
						t.Errorf("the repeat carries the stored value %q", name)
					}
				}
			}
			seedExec(t, rig.database, "delete a noted session", `delete from agent_sessions where id = $1`, deletedSession)
			for index, row := range rows {
				t.Run("nothing_private/"+row.name, func(t *testing.T) { requireSame(t, "while nothing is private", index) })
			}
			rig.makePrivate(t)
			for index, row := range rows {
				t.Run("private/"+row.name, func(t *testing.T) {
					if row.kept {
						requireSame(t, "while every noted item is readable", index)
						return
					}
					again := send(index)
					want := withheldAnswer("CONFLICT")
					if again.Code != http.StatusConflict || !replayed(again) || again.Body.String() != want {
						t.Errorf("the repeat answered %d, replayed=%t, %s; want 409 %s", again.Code, replayed(again), again.Body, want)
					}
					if length := again.Header().Get("Content-Length"); length != "" || again.Header().Get("Retry-After") != "7" {
						t.Errorf("the repeat has the headers %v, want the first answer's without its length", again.Header())
					}
				})
			}
			if runs.Load() != ran {
				t.Errorf("the repeats ran the write %d times, want none", runs.Load()-ran)
			}
			var stored http.Header
			if err := rig.database.Pool.QueryRow(t.Context(), `select headers from request_keys where idempotency_key = 'noted-3'`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if len(stored[storedRefusalItems]) != 1 {
				t.Errorf("the refusal's items are not stored: %v", stored)
			}
			takeSuccessorValues(stored)
			for name := range stored {
				if strings.HasPrefix(name, storedSuccessorValue) {
					t.Errorf("an older build would send the stored value %q", name)
				}
			}
		})
	}
}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======

func TestAKeptRefusalIsHeldToItsRoutesCheckAndToItsItems(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			seedMember(t, rig.database, rig.deps, "bob", "full", "")
			served := rig.served
			const pattern = "/test/stored-refusal/writes"
			var (
				runs         atomic.Int32
				allowRefusal atomic.Bool
				refusalCalls atomic.Int32
				successCalls atomic.Int32
				seenStatus   atomic.Int32
				seenBody     atomic.Value
				answerStatus atomic.Int32
			)
			allowRefusal.Store(true)
			answerStatus.Store(http.StatusConflict)
			check := func(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
				if status == http.StatusCreated {
					successCalls.Add(1)
					return true
				}
				refusalCalls.Add(1)
				seenStatus.Store(int32(status))
				seenBody.Store(string(body))
				if allowRefusal.Load() {
					return true
				}
				WriteJSON(w, http.StatusConflict, errorBody{Code: "CONFLICT", Error: "conflict without hidden details"})
				return false
			}
			var route apiRoute
			if version == "v1" {
				route = v1Route(served, routeDecl{Method: http.MethodPost, Pattern: pattern},
					map[string]keyedRoute{http.MethodPost + " " + pattern: {authorizeStoredAnswer: check}})
			} else {
				route = apiRoute{
					routeRow: routeRow{Method: http.MethodPost, Pattern: pattern, AuthorizeStoredAnswer: check},
					Version:  apiV2,
				}
			}
			limit, tooLarge := routeBody(http.MethodPost, pattern)
			route.BodyLimit = routeBodyLimit{limit, tooLarge}
			mux := http.NewServeMux()
			mux.HandleFunc(http.MethodPost+" "+pattern, served.routeContext(served.keyedWrites(route, func(w http.ResponseWriter, r *http.Request) {
				run := runs.Add(1)
				var input struct {
					Items []refusalItem `json:"items"`
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Errorf("decode the test route's body: %v", err)
				}
				if input.Items != nil {
					for _, item := range input.Items {
						noteRefusalItem(r.Context(), item)
					}
					body := fmt.Sprintf(`{"code":"CONFLICT","error":"quotes hidden-item-text run=%d","quoted":["hidden-item-text"]}`, run)
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Content-Length", fmt.Sprint(len(body)))
					w.Header().Set("Retry-After", "7")
					w.WriteHeader(http.StatusConflict)
					_, _ = io.WriteString(w, body)
					return
				}
				if status := int(answerStatus.Load()); status == http.StatusConflict {
					WriteJSON(w, status, errorBody{Code: "CONFLICT", Error: fmt.Sprintf("hidden-commit-abc123 run=%d", run)})
					return
				}
				WriteJSON(w, http.StatusCreated, map[string]int32{"run": run})
			})))

			first := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 1}, "alice", "refusal-key")
			if first.Code != http.StatusConflict || replayed(first) || runs.Load() != 1 || refusalCalls.Load() != 0 {
				t.Fatalf("initial refusal: status=%d replayed=%t runs=%d hook=%d body=%s",
					first.Code, replayed(first), runs.Load(), refusalCalls.Load(), first.Body)
			}
			allowed := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 1}, "alice", "refusal-key")
			if allowed.Code != http.StatusConflict || !replayed(allowed) || !bytes.Equal(allowed.Body.Bytes(), first.Body.Bytes()) ||
				runs.Load() != 1 || refusalCalls.Load() != 1 || successCalls.Load() != 0 ||
				seenStatus.Load() != http.StatusConflict || seenBody.Load() != first.Body.String() {
				t.Fatalf("allowed refusal repeat: status=%d replayed=%t runs=%d refusalCalls=%d successCalls=%d seenStatus=%d body=%s",
					allowed.Code, replayed(allowed), runs.Load(), refusalCalls.Load(), successCalls.Load(), seenStatus.Load(), allowed.Body)
			}
			allowRefusal.Store(false)
			denied := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 1}, "alice", "refusal-key")
			if denied.Code != http.StatusConflict || replayed(denied) || runs.Load() != 1 || refusalCalls.Load() != 2 ||
				strings.Contains(denied.Body.String(), "hidden-commit-abc123") ||
				!strings.Contains(denied.Body.String(), "conflict without hidden details") {
				t.Fatalf("denied refusal repeat: status=%d replayed=%t runs=%d refusalCalls=%d body=%s",
					denied.Code, replayed(denied), runs.Load(), refusalCalls.Load(), denied.Body)
			}
			answerStatus.Store(http.StatusCreated)
			created := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 2}, "alice", "success-key")
			if created.Code != http.StatusCreated || runs.Load() != 2 {
				t.Fatalf("initial success: status=%d runs=%d body=%s", created.Code, runs.Load(), created.Body)
			}
			replayedOK := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 2}, "alice", "success-key")
			if replayedOK.Code != http.StatusCreated || !replayed(replayedOK) || runs.Load() != 2 ||
				successCalls.Load() != 1 || refusalCalls.Load() != 2 {
				t.Fatalf("success repeat: status=%d replayed=%t runs=%d successCalls=%d refusalCalls=%d body=%s",
					replayedOK.Code, replayed(replayedOK), runs.Load(), successCalls.Load(), refusalCalls.Load(), replayedOK.Body)
			}

			allowRefusal.Store(true)
			const hiddenSession, deletedSession = "noted-hidden-session", "noted-deleted-session"
			seedBroadcastSession(t, rig, hiddenSession, privateTestProject)
			seedBroadcastSession(t, rig, deletedSession, brokerTestProject)
			readable := refusalItem{Table: "issues", ID: rig.issue(t, brokerTestProject, "Stays readable", nil)}
			hidden := refusalItem{Table: "issues", ID: rig.issue(t, privateTestProject, "Becomes hidden", nil)}
			rows := []struct {
				name  string
				items []refusalItem
				kept  bool
			}{
				{"no_item", []refusalItem{}, true},
				{"a_readable_item", []refusalItem{readable}, true},
				{"a_readable_project", []refusalItem{{Table: "projects", ID: brokerTestProject}}, true},
				{"a_hidden_item_beside_a_readable_one", []refusalItem{readable, hidden}, false},
				{"a_hidden_session", []refusalItem{{Table: "agent_sessions", ID: hiddenSession}}, false},
				{"a_deleted_item", []refusalItem{{Table: "agent_sessions", ID: deletedSession}}, false},
				{"an_item_of_an_unknown_table", []refusalItem{{Table: "a_table_of_another_build", Kind: "issue", ID: readable.ID}}, false},
				{"an_item_of_no_table", []refusalItem{{ID: readable.ID}}, false},
				{"an_item_of_no_id", []refusalItem{{Table: "issues"}}, false},
			}
			send := func(index int) *httptest.ResponseRecorder {
				return keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"items": rows[index].items}, "bob", fmt.Sprintf("noted-%d", index))
			}
			refused := make([]*httptest.ResponseRecorder, len(rows))
			for index, row := range rows {
				refused[index] = send(index)
				if refused[index].Code != http.StatusConflict || replayed(refused[index]) {
					t.Fatalf("%s: the first write answered %d %s", row.name, refused[index].Code, refused[index].Body)
				}
			}
			ran := runs.Load()
			requireSame := func(t *testing.T, when string, index int) {
				t.Helper()
				again := send(index)
				if again.Code != http.StatusConflict || !replayed(again) || !bytes.Equal(again.Body.Bytes(), refused[index].Body.Bytes()) ||
					again.Header().Get("Content-Length") != refused[index].Header().Get("Content-Length") {
					t.Errorf("%s, the repeat answered %d %v %s, want the first answer %s", when, again.Code, again.Header(), again.Body, refused[index].Body)
				}
				for name := range again.Header() {
					if strings.HasPrefix(name, storedSuccessorValue) {
						t.Errorf("the repeat carries the stored value %q", name)
					}
				}
			}
			seedExec(t, rig.database, "delete a noted session", `delete from agent_sessions where id = $1`, deletedSession)
			for index, row := range rows {
				t.Run("nothing_private/"+row.name, func(t *testing.T) { requireSame(t, "while nothing is private", index) })
			}
			rig.makePrivate(t)
			for index, row := range rows {
				t.Run("private/"+row.name, func(t *testing.T) {
					if row.kept {
						requireSame(t, "while every noted item is readable", index)
						return
					}
					again := send(index)
					want := withheldAnswer("CONFLICT")
					if again.Code != http.StatusConflict || !replayed(again) || again.Body.String() != want {
						t.Errorf("the repeat answered %d, replayed=%t, %s; want 409 %s", again.Code, replayed(again), again.Body, want)
					}
					if length := again.Header().Get("Content-Length"); length != "" || again.Header().Get("Retry-After") != "7" {
						t.Errorf("the repeat has the headers %v, want the first answer's without its length", again.Header())
					}
				})
			}
			if runs.Load() != ran {
				t.Errorf("the repeats ran the write %d times, want none", runs.Load()-ran)
			}
			var stored http.Header
			if err := rig.database.Pool.QueryRow(t.Context(), `select headers from request_keys where idempotency_key = 'noted-3'`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if len(stored[storedRefusalItems]) != 1 {
				t.Errorf("the refusal's items are not stored: %v", stored)
			}
			// A build that knows no items takes every value under this prefix off, so it sends none.
			takeSuccessorValues(stored)
			for name := range stored {
				if strings.HasPrefix(name, storedSuccessorValue) {
					t.Errorf("an older build would send the stored value %q", name)
				}
			}
		})
	}
}
>>>>>>> origin/legion/i19-e812
