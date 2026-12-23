package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineWakeUsesEnvoyForTheDeclaredSession(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	at := w.clockNow()
	const session = "architect-session"
	wait := record.EngineWait{ID: "after-report", AttemptID: "00000000-0000-4000-8000-000000000012",
		Issue: "TEST-215", RunEpoch: 2, ModeEpoch: 1, SessionID: session,
		WaitingOn: "a report", DeclaredAt: at.Add(-time.Hour), Deadline: at}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		a := record.SessionAttempt{ID: wait.AttemptID, Issue: wait.Issue, Revision: 10, RunEpoch: 2, ModeEpoch: 1,
			Role: "architect", Claim: "legion-test-test-215-architect", IntentAt: wait.DeclaredAt}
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
	type sentWake struct {
		Target  string `json:"target_session"`
		Source  string `json:"source_session"`
		Text    string `json:"message"`
		ID      string `json:"idempotency_key"`
		Handoff *bool  `json:"handoff"`
	}
	requests := make(chan sentWake, 2)
	listener := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var sent sentWake
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" || json.NewDecoder(req.Body).Decode(&sent) != nil {
			http.Error(rw, "wrong Envoy send", http.StatusBadRequest)
			return
		}
		requests <- sent
		_, _ = rw.Write([]byte(`{"event_id":"wake-event"}`))
	}))
	defer listener.Close()
	w.outbox.notices = notify.New(listener.URL, "")
	for range 2 {
		if err := w.deliverEngineWake(ctx, wait); err != nil {
			t.Fatal(err)
		}
	}
	if len(requests) != 1 {
		t.Fatalf("sent %d wakes, want one", len(requests))
	}
	sent := <-requests
	if sent.Target != session || sent.Source != "legion-daemon:TEST" || sent.Handoff == nil || *sent.Handoff ||
		sent.ID != "engine-wait:"+wait.AttemptID+":"+wait.ID || sent.Text != "Your wait ended. Read your work record in Dispatch." {
		t.Fatalf("wrong exact-session wake: %d requests, %+v", len(requests), sent)
	}
}
