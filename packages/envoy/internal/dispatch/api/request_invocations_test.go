package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestInvocationReadUnionsAllStoredStepsWithoutTruncating(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into request_invocations (login, invocation_id, generation, digest)
		values ('alice', 'many-steps', '40000000-0000-4000-8000-000000000001', $1)`, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `with keys as (
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status)
		select 'alice', '/40000000-0000-4000-8000-000000000001/step-' || lpad(n::text, 3, '0'), 'digest', 'POST', '/test', null, 204
		from generate_series(1, 201) n returning login, idempotency_key
	)
	insert into request_invocation_steps (login, generation, step_key, physical_key)
	select login, '40000000-0000-4000-8000-000000000001', split_part(idempotency_key, '/', 3), idempotency_key from keys`); err != nil {
		t.Fatal(err)
	}
	var keys, states []string
	var statuses []*int
	for n := 1; n <= 201; n++ {
		keys = append(keys, fmt.Sprintf("step-%03d", n))
		states = append(states, "answered")
		statuses = append(statuses, new(204))
	}
	requireInvocationRead(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/many-steps", nil, "alice"), "many-steps", new(strings.Repeat("a", 64)), keys, states, statuses)
	keys, states, statuses = append(keys, "unsent"), append(states, "none"), append(statuses, nil)
	requireInvocationRead(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/many-steps?step_key=unsent&step_key=step-001&step_key=unsent", nil, "alice"), "many-steps", new(strings.Repeat("a", 64)), keys, states, statuses)
	for _, query := range []string{"?step_key=", "?step_key=bad/key", "?step_key=%22quoted%22", "?step_key=" + strings.Repeat("a", 129), "?unknown=step"} {
		if response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/many-steps"+query, nil, "alice"); response.Code != http.StatusBadRequest {
			t.Errorf("query %q: %d %s, want 400", query, response.Code, response.Body)
		}
	}
}

func TestInvocationStepRecoveryKeepsItsLogicalEchoAndRunsOnce(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "INVREC", "Invocation recovery")
	target := "/api/v2/issues/" + issue + "/comments"
	digest := strings.Repeat("A", 64)
	body := map[string]any{"body": "Only one recovered comment."}
	first := invocationRequest(t, handler, http.MethodPost, target, body, "alice", "Recovery-ID", digest, `"note"`)
	if first.Code != http.StatusCreated || first.Header().Get("Idempotency-Key") != `"note"` {
		t.Fatalf("first: %d %s echo=%q", first.Code, first.Body, first.Header().Get("Idempotency-Key"))
	}
	var physical string
	if err := database.Pool.QueryRow(t.Context(), `select physical_key from request_invocation_steps where login = 'alice' and step_key = 'note'`).Scan(&physical); err != nil {
		t.Fatal(err)
	}
	loseAnswer(t, database, physical)
	for _, key := range []string{"note", `"note"`} {
		again := invocationRequest(t, handler, http.MethodPost, target, body, "alice", "Recovery-ID", digest, key)
		if again.Code != http.StatusCreated || !replayed(again) || again.Header().Get("Idempotency-Key") != key {
			t.Fatalf("recovered step: %d %s echo=%q, want 201 replay with current %q", again.Code, again.Body, again.Header().Get("Idempotency-Key"), key)
		}
	}
	if countRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatal("recovering an invocation comment posted it again")
	}
	for _, changed := range []struct{ id, digest string }{{"recovery-id", digest}, {"Recovery-ID", strings.ToLower(digest)}} {
		response := invocationRequest(t, handler, http.MethodPost, target, body, "alice", changed.id, changed.digest, "another")
		if changed.id == "Recovery-ID" {
			if code, _ := refusalOf(t, response); response.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
				t.Fatalf("digest case was normalized: %d %s", response.Code, response.Body)
			}
		} else if response.Code != http.StatusCreated || replayed(response) {
			t.Fatalf("invocation id case was normalized: %d %s", response.Code, response.Body)
		}
	}
}

func TestInvocationMetadataOnlyWritesDoNotMarkAStepCommitted(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	mux := rig.v2Writes(func(w http.ResponseWriter, r *http.Request) {
		run := rig.runs.Add(1)
		tx, err := rig.database.Pool.Begin(r.Context())
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		defer tx.Rollback(r.Context())
		if _, err := tx.Exec(r.Context(), `update request_invocations set digest = digest where invocation_id = 'metadata-only'`); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if _, err := tx.Exec(r.Context(), `update request_invocation_steps set physical_key = physical_key where step_key = 'step'`); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if run == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		answerRun(run, w, r)
	})
	send := func() *httptest.ResponseRecorder {
		return invocationRequest(t, mux, http.MethodPost, "/api/v2/test/a/writes", nil, "alice", "metadata-only", strings.Repeat("a", 64), "step")
	}
	if first := send(); first.Code != http.StatusInternalServerError {
		t.Fatalf("first attempt: %d %s, want 500", first.Code, first.Body)
	}
	if again := send(); again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2 {
		t.Fatalf("metadata-only failed attempt became committed: %d %s runs=%d", again.Code, again.Body, rig.runs.Load())
	}
}

func TestInvocationFirstClaimWaitsForItsMetadataLock(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "INVLOCK", "Invocation row locking")
	callHandler, pid := oneConnectionHandler(t, deps)
	if _, err := database.Pool.Exec(t.Context(), `insert into request_invocations (login, invocation_id, generation, digest, created_at)
		values ('alice', 'locked-call', gen_random_uuid(), $1, now() - interval '25 hours')`, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `select 1 from request_invocations where login = 'alice' and invocation_id = 'locked-call' for update`); err != nil {
		t.Fatal(err)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answers <- invocationRequest(t, callHandler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "After row lock"}, "alice", "locked-call", strings.Repeat("b", 64), "note")
	}()
	if response, early := storetest.WaitForQueuedBehind(t, tx, pid, answers); early {
		t.Fatalf("rebind answered before its metadata row lock was released: %d %s", response.Code, response.Body)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the expired invocation's locked rebind", answers)
	if response.Code != http.StatusCreated {
		t.Fatalf("rebind after lock release: %d %s", response.Code, response.Body)
	}
}
