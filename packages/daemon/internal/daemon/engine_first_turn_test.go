package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestFirstRequestedTurnWaitsForReceiptAndUsesEnvoy(t *testing.T) {
	t.Parallel()
	w, _, requested := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const session = "requested-implementer"
	a := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000019", Issue: requested.IssueKey, Revision: 10,
		RunEpoch: 2, ModeEpoch: 1, Role: "implementer", RequestID: requested.Payload.RequestID,
		RuntimeHandle: requested.Payload.RuntimeHandle, Claim: "legion-test-test-215-implementer", IntentAt: w.clockNow()}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.WantSessionAttempt(ctx, tx, a); err != nil {
			return err
		}
		_, _, err := record.StartSessionAttempt(ctx, tx, a.ID, 1, session)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	type message struct {
		Target        string `json:"target_session"`
		Source        string `json:"source"`
		SourceSession string `json:"source_session"`
		Text          string `json:"message"`
		Key           string `json:"idempotency_key"`
		ConnectedOnly bool   `json:"connected_only"`
	}
	messages := make(chan message, 2)
	listener := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var received message
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" || json.NewDecoder(req.Body).Decode(&received) != nil {
			http.Error(rw, "wrong Envoy send", http.StatusBadRequest)
			return
		}
		messages <- received
		_, _ = rw.Write([]byte(`{"event_id":"first-turn-event"}`))
	}))
	defer listener.Close()
	w.outbox.notices = notify.New(listener.URL, "")
	retries := make(engineDeliveryRetries)
	if _, err := w.engineWaitPass(ctx, retries); err != nil || len(messages) != 0 {
		t.Fatalf("an unreceipted start sent %d messages, error %v", len(messages), err)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, accepted, err := record.RunSessionAttempt(ctx, tx, a.ID, 1, session, w.clockNow())
		if err == nil && !accepted {
			t.Fatal("the exact reserved session did not acquire its receipt")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := w.engineWaitPass(ctx, retries); err != nil {
			t.Fatal(err)
		}
	}
	if len(messages) != 1 {
		t.Fatalf("the receipted request sent %d first turns, want one", len(messages))
	}
	got := <-messages
	if got.Target != session || got.Source != "agent" || got.SourceSession != "legion-daemon:TEST" || !got.ConnectedOnly ||
		got.Key != "engine-first-turn:"+a.ID || got.Text != "Begin the work described under Your work in your session instructions." {
		t.Fatalf("unexpected first turn: %+v", got)
	}
}
