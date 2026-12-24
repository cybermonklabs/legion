package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	const token = "first-turn-fixture-bearer"
	natsURL := testnats.InProcessURL(t)
	listener := startIdleRigListener(t, natsURL, "first-turn-fixture", "ENVOY_API_TOKEN="+token)
	conn := testnats.Connect(t, natsURL)
	if _, err := conn.Subscribe(idleRigDeliverSubjectPrefix+session, func(frame *nats.Msg) {
		if frame.Reply != "" {
			if err := frame.Respond([]byte(idleRigRelayDone)); err != nil {
				t.Error(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	registration := fmt.Sprintf(`{"session_id":%q,"dir":"/test","title":"First turn","topics":[],"self_subscribed":true,"capabilities":["aside"],"delivery":{"consumer":true,"epoch":"first-turn-fixture"}}`, session)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, listener.url+"/v1/interests/subscribe", strings.NewReader(registration))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	if status, body := listener.answer(request); status != http.StatusOK {
		t.Fatalf("register the recipient: %d %s", status, body)
	}
	listenerURL, err := url.Parse(listener.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(listenerURL)
	type message struct {
		Target        string `json:"target_session"`
		Source        string `json:"source"`
		SourceSession string `json:"source_session"`
		Text          string `json:"message"`
		Key           string `json:"idempotency_key"`
		ConnectedOnly bool   `json:"connected_only"`
	}
	messages := make(chan message, 2)
	capture := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		var received message
		if err != nil || req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" || json.Unmarshal(body, &received) != nil {
			http.Error(rw, "wrong Envoy send", http.StatusBadRequest)
			return
		}
		messages <- received
		req.Body = io.NopCloser(bytes.NewReader(body))
		proxy.ServeHTTP(rw, req)
	}))
	t.Cleanup(capture.Close)
	w.outbox.notices = notify.New(capture.URL, token)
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
	stream, err := workflowJetStream(t, natsURL).Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	subject := "notifications.agent." + session
	stored, err := stream.GetLastMsgForSubject(ctx, subject)
	if err != nil {
		t.Fatalf("read the listener's stored envelope on %s: %v", subject, err)
	}
	var envelope struct {
		Attempt        string `json:"recipient_attempt"`
		DedupeKey      string `json:"dedupe_key"`
		PayloadSummary string `json:"payload_summary"`
		Payload        string `json:"payload"`
	}
	if err := json.Unmarshal(stored.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.DedupeKey != "agent."+session+".engine-first-turn:"+a.ID ||
		envelope.PayloadSummary != got.Text || envelope.Payload != "" {
		t.Fatalf("stored first turn changed its key or body: %s", stored.Data)
	}
	if envelope.Attempt != a.ID {
		t.Fatalf("stored first-turn recipient_attempt = %q, want %q", envelope.Attempt, a.ID)
	}
}
