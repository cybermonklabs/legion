package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineWakeUsesEnvoyForTheDeclaredSession(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	wait := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000012", "architect-session", true)
	assertEngineWake(t, ctx, w, wait)
}

func seedEngineWait(t *testing.T, ctx context.Context, w *workflowRuntime, attemptID, session string, ready bool) record.EngineWait {
	t.Helper()
	at := w.clockNow()
	wait := record.EngineWait{ID: "after-report", AttemptID: attemptID,
		Issue: "TEST-215", RunEpoch: 2, ModeEpoch: 1, SessionID: session,
		WaitingOn: "a report", DeclaredAt: at.Add(-time.Hour), Deadline: at}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		a := record.SessionAttempt{ID: wait.AttemptID, Issue: wait.Issue, Revision: 10, RunEpoch: 2, ModeEpoch: 1,
			Role: "architect", Claim: "legion-test-test-215-" + session, IntentAt: wait.DeclaredAt}
		if _, _, err := record.WantSessionAttempt(ctx, tx, a); err != nil {
			return err
		}
		if _, _, err := record.StartSessionAttempt(ctx, tx, a.ID, 1, session); err != nil {
			return err
		}
		if _, _, err := record.RunSessionAttempt(ctx, tx, a.ID, 1, session, wait.DeclaredAt); err != nil {
			return err
		}
		if _, accepted, err := record.RegisterEngineWait(ctx, tx, wait); err != nil || !accepted {
			t.Fatalf("declare wait: accepted %v, error %v", accepted, err)
		}
		if !ready {
			return nil
		}
		if err := record.MarkEngineWaitFact(ctx, tx, record.EngineWaitKey{AttemptID: a.ID, WaitID: wait.ID}, at); err != nil {
			return err
		}
		if woken, err := record.ResolveEngineWait(ctx, tx, a.ID, wait.ID, at); err != nil || !woken {
			t.Fatalf("resolve deadline: woken %v, error %v", woken, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return wait
}

func assertEngineWake(t *testing.T, ctx context.Context, w *workflowRuntime, wait record.EngineWait) {
	t.Helper()
	type sentWake struct {
		Target        string `json:"target_session"`
		Source        string `json:"source_session"`
		Text          string `json:"message"`
		ID            string `json:"idempotency_key"`
		ConnectedOnly bool   `json:"connected_only"`
	}
	requests := make(chan sentWake, 2)
	listener := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var sent sentWake
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" || json.NewDecoder(req.Body).Decode(&sent) != nil {
			http.Error(rw, "wrong Envoy send", http.StatusBadRequest)
			return
		}
		if err := store.Transact(pg.Worker(req.Context(), pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
			a, found, err := record.ReadSessionAttempt(ctx, tx, wait.AttemptID)
			if err != nil || !found || a.State != record.SessionRunning {
				return fmt.Errorf("wake recipient sees attempt state %q, want running (error %v)", a.State, err)
			}
			return nil
		}); err != nil {
			t.Error(err)
			http.Error(rw, err.Error(), http.StatusConflict)
			return
		}
		requests <- sent
		_, _ = rw.Write([]byte(`{"event_id":"wake-event"}`))
	}))
	defer listener.Close()
	w.outbox.notices = notify.New(listener.URL, "")
	facts := make(chan engineevent.EngineSessionFactRequest, 2)
	now := w.clockNow()
	w.now = func() time.Time { return now }
	writer := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+wait.Issue {
			rw.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(rw, `{"key":%q,"project":"TEST","status":"in_progress","last_seq":10}`, wait.Issue)
			return
		}
		var fact engineevent.EngineSessionFactRequest
		if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/"+wait.Issue+"/session-facts" ||
			json.NewDecoder(req.Body).Decode(&fact) != nil {
			http.Error(rw, "wrong Dispatch request", http.StatusBadRequest)
			return
		}
		facts <- fact
		if len(facts) == 1 {
			http.Error(rw, "the answer was lost", http.StatusServiceUnavailable)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":12,"result":null}`, fact.RequestID)
	}))
	defer writer.Close()
	client := dispatch.New(writer.URL, 1, nil)
	w.dispatch, w.engineFacts = client, client
	if err := w.deliverEngineWake(ctx, wait); err != nil {
		t.Fatal(err)
	}
	retries := make(engineDeliveryRetries)
	if err := w.recordEngineWakeFacts(ctx, retries); err == nil {
		t.Fatal("the lost wake fact was not reported")
	}
	now = now.Add(time.Second)
	if err := w.deliverEngineWake(ctx, wait); err != nil {
		t.Fatal(err)
	}
	if err := w.recordEngineWakeFacts(ctx, retries); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 {
		t.Fatalf("sent %d wakes, want one", len(requests))
	}
	sent := <-requests
	if sent.Target != wait.SessionID || sent.Source != "legion-daemon:TEST" || !sent.ConnectedOnly ||
		sent.ID != "engine-wait:"+wait.AttemptID+":"+wait.ID || sent.Text == "" {
		t.Fatalf("wrong exact-session wake: %d requests, %+v", len(requests), sent)
	}
	if len(facts) != 2 {
		t.Fatalf("posted %d running facts for the wake, want a post and its retry", len(facts))
	}
	first, fact := <-facts, <-facts
	if first.RequestID != fact.RequestID {
		t.Fatalf("wake fact changed request identity: %s, %s", first.RequestID, fact.RequestID)
	}
	if fact.State != "running" || fact.Cause != "running" || fact.SessionAttempt != wait.AttemptID ||
		fact.SessionID == nil || *fact.SessionID != wait.SessionID {
		t.Fatalf("wrong Dispatch wake fact: %+v", fact)
	}
}

func TestEngineWaitPassIsolatesFailedFactsAndStoppedRecipients(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	now := w.clockNow()
	w.now = func() time.Time { return now }
	failed := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000010", "fact-failed", false)
	stopped := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000011", "stopped-session", true)
	running := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000012", "running-session", false)
	sent := make(chan string, 6)
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/messages/send":
			var msg struct {
				Target        string `json:"target_session"`
				ConnectedOnly bool   `json:"connected_only"`
			}
			if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
			sent <- msg.Target
			if msg.Target == stopped.SessionID && msg.ConnectedOnly {
				http.Error(rw, "the session is stopped", http.StatusConflict)
			}
		case "/api/v2/issues/TEST-215":
			rw.Header().Set("Content-Type", "application/json")
			fmt.Fprint(rw, `{"key":"TEST-215","project":"TEST","status":"in_progress","last_seq":10}`)
		case "/api/v2/issues/TEST-215/session-facts":
			var fact engineevent.EngineSessionFactRequest
			if err := json.NewDecoder(req.Body).Decode(&fact); err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
			if fact.SessionAttempt == failed.AttemptID {
				http.Error(rw, "the answer was lost", http.StatusServiceUnavailable)
				return
			}
			rw.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":12,"result":null}`, fact.RequestID)
		default:
			http.NotFound(rw, req)
		}
	}))
	defer server.Close()
	w.outbox.notices = notify.New(server.URL, "")
	client := dispatch.New(server.URL, 1, nil)
	w.dispatch, w.engineFacts = client, client
	retries := make(engineDeliveryRetries)
	if deadline, err := w.engineWaitPass(ctx, retries); !errors.Is(err, notify.ErrSessionNotConnected) ||
		deadline == nil || !deadline.Equal(now.Add(time.Second)) {
		t.Fatalf("settle with a stopped session: retry at %v, error %v", deadline, err)
	}
	if got := len(sent); got != 2 {
		t.Fatalf("addressed %d sessions, want the stopped recipient and the unrelated live recipient", got)
	}
	if _, err := w.engineWaitPass(ctx, retries); err != nil || len(sent) != 2 {
		t.Fatalf("an unrelated alert retried a backed-off action: %d sends, %v", len(sent), err)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, check := range []struct{ id, state string }{
			{failed.AttemptID, record.SessionWaiting}, {stopped.AttemptID, record.SessionWanted},
			{running.AttemptID, record.SessionRunning},
		} {
			a, found, err := record.ReadSessionAttempt(ctx, tx, check.id)
			if err != nil || !found || a.State != check.state {
				t.Fatalf("attempt %s state %s, error %v; want %s", check.id, a.State, err, check.state)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
