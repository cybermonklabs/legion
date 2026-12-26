package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	mounted := mountRow(routeRow{Method: http.MethodPost, Pattern: "/test/{thing}/writes", Versions: onlyV2})[0]
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v2/test/{thing}/writes", routeContext(withAPIVersion(apiV2, rig.server.keyedWrites(mounted, func(w http.ResponseWriter, r *http.Request) {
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
	}))))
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

func TestInvocationSendCorrelationAndReceiptUseLogicalKeys(t *testing.T) {
	t.Parallel()
	t.Run("send correlation", func(t *testing.T) {
		listener, _ := newBroadcastListener(t, agentSessions)
		handler, database := newTargetedMessageHandler(t, listener.URL)
		const path = "/api/v2/agents/s1/messages"
		const logical = "invocation-send"
		body := map[string]any{"body": "Correlate the invocation's direct send.", "delivery": "aside"}
		first := invocationRequest(t, handler, http.MethodPost, path, body, "alice", "send-correlation", strings.Repeat("a", 64), `"`+logical+`"`)
		if first.Code != http.StatusCreated || first.Header().Get("Idempotency-Key") != `"`+logical+`"` {
			t.Fatalf("invocation send: %d %s echo=%q", first.Code, first.Body, first.Header().Get("Idempotency-Key"))
		}
		message := decodeBody[model.Message](t, first)
		var public, physical string
		if err := database.Pool.QueryRow(t.Context(), `
			select c.send_request_key, s.physical_key
			from message_send_request_keys c
			join request_invocation_steps s on s.login = 'alice' and s.step_key = $2
			join request_invocations i on i.login = s.login and i.generation = s.generation
			where c.message_id = $1 and i.invocation_id = 'send-correlation'
		`, message.ID, logical).Scan(&public, &physical); err != nil {
			t.Fatalf("read the direct send's correlation and storage keys: %v", err)
		}
		if public != logical || !strings.HasPrefix(physical, "/") || !strings.HasSuffix(physical, "/"+logical) {
			t.Fatalf("stored public key=%q physical key=%q, want logical correlation separate from generation-scoped storage", public, physical)
		}
		for _, login := range []string{"alice", "bob"} {
			v1 := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, login)
			v2 := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
			if v1.Code != http.StatusOK || v2.Code != http.StatusOK {
				t.Fatalf("%s's conversation reads: v1=%d %s v2=%d %s", login, v1.Code, v1.Body, v2.Code, v2.Body)
			}
			old := decodeBody[[]agentConversationRead](t, v1)
			current := decodeBody[page[agentMessageV2]](t, v2)
			if len(old) != 1 || len(current.Items) != 1 || old[0].Message.ID != message.ID || current.Items[0].ID != message.ID {
				t.Fatalf("%s's reads do not show the invocation send: v1=%s v2=%s", login, v1.Body, v2.Body)
			}
			for _, key := range []*string{old[0].Message.SendRequestKey, current.Items[0].SendRequestKey} {
				if login == "alice" && (key == nil || *key != logical) {
					t.Fatalf("author's conversation key=%v, want logical %q", key, logical)
				}
				if login != "alice" && key != nil {
					t.Fatalf("another person's conversation exposed key %q", *key)
				}
			}
			if strings.Contains(v1.Body.String(), physical) || strings.Contains(v2.Body.String(), physical) {
				t.Fatalf("a conversation exposed the physical invocation key: v1=%s v2=%s", v1.Body, v2.Body)
			}
		}
		again := invocationRequest(t, handler, http.MethodPost, path, body, "alice", "send-correlation", strings.Repeat("a", 64), logical)
		if again.Code != http.StatusCreated || !replayed(again) || decodeBody[model.Message](t, again).ID != message.ID ||
			again.Header().Get("Idempotency-Key") != logical {
			t.Fatalf("invocation send replay: %d %s echo=%q", again.Code, again.Body, again.Header().Get("Idempotency-Key"))
		}
		if countRows(t, database, `select count(*) from messages where target = 'session:s1'`) != 1 {
			t.Fatal("replaying the invocation send wrote another message")
		}
	})
	t.Run("first-handling receipt", func(t *testing.T) {
		const key = "receipt-step"
		const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
		var messageID, envelope string
		var readAt time.Time
		reads := 0
		seam := acceptReceiptSeam{
			AgentPublisher: NewAgentPublishRecorder(),
			read: func(_ context.Context, session, message string, attempt int, gotKey, gotToken string) (time.Time, string, error) {
				reads++
				if session != "s1" || message != messageID || attempt != 1 || gotKey != key || gotToken != token {
					t.Errorf("receipt lookup got session=%q message=%q attempt=%d key=%q token=%q, want the exact logical first-handling identity", session, message, attempt, gotKey, gotToken)
				}
				return readAt, envelope, nil
			},
		}
		handler, database, root, _, _ := directConversationOn(t, "alice", testServerOptions{agentPublisher: seam})
		messageID = root.ID
		if err := database.Pool.QueryRow(t.Context(), `
			update message_deliveries set created_at = now() - interval '61 seconds'
			where message_id = $1 and attempt = 1 returning now(), envelope_id
		`, messageID).Scan(&readAt, &envelope); err != nil {
			t.Fatalf("age the pinned Send for its first-handling proof: %v", err)
		}
		send := func() *httptest.ResponseRecorder {
			request := jsonRequest(t, http.MethodPut, "/api/v2/messages/"+messageID+"/deliveries/1/state",
				map[string]any{"state": "accepted", "actor": map[string]string{"kind": "session", "id": "s1"}, "first_handling": token}, nil)
			request.Header.Set("Authorization", "Bearer agent-token")
			request.Header.Set("Idempotency-Key", `"`+key+`"`)
			request.Header.Set("Dispatch-Invocation-Id", "accept-receipt")
			request.Header.Set("Dispatch-Invocation-Digest", strings.Repeat("b", 64))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		if first := send(); first.Code != http.StatusOK || reads != 1 {
			t.Fatalf("invocation receipt acceptance: %d %s with %d proof reads, want 200 and one logical-key lookup", first.Code, first.Body, reads)
		}
		if again := send(); again.Code != http.StatusOK || !replayed(again) || reads != 1 {
			t.Fatalf("invocation receipt replay: %d %s with %d proof reads, want 200 replay without another lookup", again.Code, again.Body, reads)
		}
	})
}
