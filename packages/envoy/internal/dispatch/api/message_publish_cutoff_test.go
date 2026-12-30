package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func newFixedStartFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC))
}

func newTakeOverWindowServer(t testing.TB, options testServerOptions) (http.Handler, *store.Store, Deps) {
	t.Helper()
	options.takeoverWindow = listenerTakeoverWindow
	return newTestServer(t, options)
}

func requireCreatedMessage(t *testing.T, response *httptest.ResponseRecorder) model.Message {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.Message](t, response)
}

func queuedAttempt(t *testing.T, database *store.Store, messageID string) model.MessageDelivery {
	t.Helper()
	relayOutOfItsRetries(t, database, messageID)
	return settledMessageDelivery(t, database, messageID, 1)
}

type failingAgentPublisher struct{ err error }

func (p failingAgentPublisher) PublishReportingDuplicateWithin(context.Context, contracts.Envelope) (bool, error) {
	return false, p.err
}

type agentPublisherFunc func(context.Context, contracts.Envelope) (bool, error)

func (p agentPublisherFunc) PublishReportingDuplicateWithin(ctx context.Context, envelope contracts.Envelope) (bool, error) {
	return p(ctx, envelope)
}

type listenerSendBody struct {
	TargetSession  string          `json:"target_session"`
	Source         string          `json:"source"`
	Message        string          `json:"message"`
	Payload        *string         `json:"payload"`
	IdempotencyKey string          `json:"idempotency_key"`
	Urgency        string          `json:"urgency"`
	ExpectsReply   json.RawMessage `json:"expects_reply"`
}

func (body listenerSendBody) storedBy(t *testing.T, got contracts.Envelope) contracts.Envelope {
	t.Helper()
	expectsReply, err := listenerwire.ParseExpectsReply(body.ExpectsReply)
	if err != nil {
		t.Fatalf("the send's expects_reply %s: %v", body.ExpectsReply, err)
	}
	want := contracts.AgentSendEnvelope(body.TargetSession, body.IdempotencyKey, contracts.Message{
		Source: body.Source, Text: body.Message, Payload: body.Payload, Urgency: body.Urgency, ExpectsReply: expectsReply,
	})
	want.EventID, want.SourceEventID, want.IssuedAt, want.TraceID = got.EventID, got.SourceEventID, got.IssuedAt, got.TraceID
	return want
}

func sendFindsNoSessionListener(t *testing.T) (*httptest.Server, func() []listenerSendBody) {
	t.Helper()
	var mu sync.Mutex
	var sends []listenerSendBody
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var body listenerSendBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the listener send: %v", err)
			}
			mu.Lock()
			sends = append(sends, body)
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener, func() []listenerSendBody {
		mu.Lock()
		defer mu.Unlock()
		return append([]listenerSendBody(nil), sends...)
	}
}

func relayOnce(t *testing.T, served *server, database *store.Store, messageID string) error {
	t.Helper()
	intents, err := readDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid and state = 'pending'`, messageID)
	if err != nil || len(intents) != 1 {
		t.Fatalf("message %s's pending delivery intents = %+v (%v), want one", messageID, intents, err)
	}
	_, err = served.background().RelayIntent(context.Background(), intents[0], nil, model.Fence{})
	return err
}

func requireIntentPendingAndClaimed(t *testing.T, database *store.Store, messageID string) {
	t.Helper()
	intents, err := readDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid`, messageID)
	if err != nil || len(intents) != 1 || intents[0].State != model.IntentPending {
		t.Fatalf("message %s's delivery intents = %+v (%v), want one still pending", messageID, intents, err)
	}
	var claimFree bool
	if err := database.Pool.QueryRow(context.Background(), `
		select `+model.DeliveryClaimFreeSQL+` from comment_deliveries where comment_id = $1 and attempt = 1
	`, messageID).Scan(&claimFree); err != nil {
		t.Fatalf("read the claim of message %s's attempt 1: %v", messageID, err)
	}
	if claimFree {
		t.Fatalf("message %s's pending attempt 1 is claim-free, so an older build's sender may take it; want the relay's claim kept", messageID)
	}
}

func TestDispatchQueuedPublishWrappedCutoffLeavesAttemptPending(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		cutoff error
		noSend bool
	}{
		{"not started", errQueuedPublishNotStartedAtExit, true},
		{"wait ended", errQueuedPublishWaitAtExit, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := stoppedAndLive(t)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: shortTakeoverWindow,
				agentPublisher: failingAgentPublisher{err: fmt.Errorf("queue publish: %w", row.cutoff)},
			})
			message := requireCreatedMessage(t, postAgentMessage(t, handler, "ghost", map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
			}, "alice"))
			err := relayOnce(t, served, database, message.ID)
			if !errors.Is(err, row.cutoff) {
				t.Fatalf("the relay's try answered %v, want the cutoff %v", err, row.cutoff)
			}
			if marked := errors.Is(err, model.ErrRelayUnsent); marked != row.noSend {
				t.Fatalf("the relay's try answered %v, saying it made no send: %t; want %t", err, marked, row.noSend)
			}
			if got := messageAttempts(t, database, message.ID); len(got) != 1 || got[0].Attempt != 1 ||
				got[0].State != model.DeliveryStatePending || got[0].Error != nil || got[0].EnvelopeID != nil {
				t.Fatalf("stored attempts = %#v, want attempt 1 pending with no error or envelope", got)
			}
			requireIntentPendingAndClaimed(t, database, message.ID)
			if intentOfPost(t, database, message.ID).FirstTriedAt == nil {
				t.Fatal("the intent keeps no first try, want the try that the cutoff ended")
			}
			if receipts := messageDeliveryReceiptRows(t, database, message.ID); len(receipts) != 0 {
				t.Fatalf("delivery receipts = %#v, want none for the pending attempt", receipts)
			}
		})
	}
}

func TestAQueueFallbackThatEndsItsPostSaysWhetherItMayHaveBeenSent(t *testing.T) {
	t.Parallel()
	const notQueued = "no live session ghost; Dispatch could not queue it for the session: "
	for _, row := range []struct {
		name, target     string
		blank, late      bool
		sends, publishes int
		failure          string
	}{
		{name: "the stream does not confirm the publish", target: "ghost", publishes: 1,
			failure: notQueued + "the stream did not acknowledge the publish, so it may hold the message"},
		{name: "the envelope cannot be built", target: "ghost", blank: true, failure: notQueued + "payload_summary is required"},
		{name: "the limit passes before the publish", target: "ghost", late: true, failure: "no live session ghost"},
		{name: "the limit passes between the listener's send and the publish", target: "s1", late: true, sends: 1,
			failure: "no live session s1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener, sends := sendFindsNoSessionListener(t)
			fake, publishes := newFixedStartFake(), 0
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, clock: fake, takeoverWindow: shortTakeoverWindow,
				agentPublisher: agentPublisherFunc(func(context.Context, contracts.Envelope) (bool, error) {
					publishes++
					return false, bus.ErrUnacknowledged
				}),
			})
			message := requireCreatedMessage(t, postAgentMessage(t, handler, row.target, map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
			}, "alice"))
			if row.blank {
				if tag, err := database.Pool.Exec(t.Context(), `update comments set body = ' ' where id = $1`, message.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("leave a body that no envelope summarizes: %s, %v", tag, err)
				}
			}
			intent := intentOfPost(t, database, message.ID)
			fake.Set(intent.DayEnd().Add(-time.Minute))
			outcome, err := served.background().RelayIntent(t.Context(), intent, nil, model.Fence{OnAnswered: func() {
				if row.late {
					fake.Set(intent.DayEnd().Add(time.Minute))
				}
			}})
			if err != nil || !outcome.Settled || outcome.State != model.IntentFailed {
				t.Fatalf("the relay answered %+v, %v; want the intent settled failed", outcome, err)
			}
			if sent := len(sends()); sent != row.sends || publishes != row.publishes {
				t.Errorf("the relay made %d sends and %d publishes, want %d and %d", sent, publishes, row.sends, row.publishes)
			}
			if unsent := row.sends+row.publishes == 0; outcome.Unsent != unsent {
				t.Errorf("the relay answered %+v, saying it made no send: %t; want %t", outcome, outcome.Unsent, unsent)
			}
			if stored := intentOfPost(t, database, message.ID); stored.State != model.IntentFailed ||
				deref(stored.LastError) != row.failure || stored.FirstTriedAt == nil {
				t.Errorf("the relay left %+v, want it failed with %q and its first try kept", stored, row.failure)
			}
		})
	}
}

func TestDispatchQueuedPublishCutoffRecordsTheReceiptOwedByAReply(t *testing.T) {
	t.Parallel()
	listener := stoppedAndLive(t)
	publishing := make(chan contracts.Envelope, 1)
	released, releasePublish := heldUntilReleased(t)
	defer releasePublish()
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: shortTakeoverWindow, relay: true,
		agentPublisher: agentPublisherFunc(func(_ context.Context, envelope contracts.Envelope) (bool, error) {
			publishing <- envelope
			<-released
			return false, fmt.Errorf("queue publish: %w", errQueuedPublishWaitAtExit)
		}),
	})
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/agents/ghost/messages", map[string]any{
		"body": "Can you pick up the deploy?", "delivery": "steer",
	}, "alice")
	created := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		created <- response
	}()

	envelope := testwait.Receive(t, "the queued publish to reach the publisher", publishing)
	frame := decodeDeliveryFrame(t, map[string]any{"payload": envelope.Payload})
	messageID := frame.Event.Payload.ID
	reply := requireCreatedMessage(t, bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "ghost"}, "attempt": frame.Delivery.Attempt,
		"body": "Already on it.",
	}))
	if receipts := messageDeliveryReceiptRows(t, database, messageID); len(receipts) != 0 {
		t.Fatalf("delivery receipts before the publisher returns = %#v, want none", receipts)
	}
	releasePublish()

	message := requireCreatedMessage(t, testwait.Receive(t, "the message create to answer after the publish cutoff", created))
	if message.ID != messageID {
		t.Fatalf("created message = %s, want %s from the queued frame", message.ID, messageID)
	}
	if got := messageAttempts(t, database, messageID); len(got) != 1 || got[0].Attempt != 1 ||
		got[0].State != model.DeliveryStateSent || got[0].SessionID != "ghost" || deref(got[0].ReplyID) != reply.ID ||
		got[0].Error != nil || got[0].EnvelopeID != nil || got[0].Duplicate {
		t.Fatalf("stored attempts = %#v, want attempt 1 sent with reply %s and no publish result", got, reply.ID)
	}
	want := deliveryReceipt{Attempt: 1, State: model.DeliveryStateSent}
	if receipts := messageDeliveryReceiptRows(t, database, messageID); len(receipts) != 1 || receipts[0] != want {
		t.Fatalf("delivery receipts = %#v, want exactly one %#v for the actual reply", receipts, want)
	}
}

// A deployment with no bus to publish on - NATS disabled, no test hooks - records a targeted
// message to a session no store of the listener's holds failed, as it did before Dispatch queued
// any, from the registry's 404 and from the send's alike.
func TestATargetedMessageWithNoPublisherFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		listener func(t *testing.T) *httptest.Server
	}{
		{name: "the registry holds no record", listener: func(t *testing.T) *httptest.Server {
			live := false
			sent := []map[string]any{}
			listener := sessionListener(t, &live, &sent)
			testcleanup.Add(t, listener.Close)
			return listener
		}},
		{name: "the send finds no record", listener: func(t *testing.T) *httptest.Server {
			listener, _ := sendFindsNoSessionListener(t)
			return listener
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, database, _ := newTakeOverWindowServer(t, testServerOptions{
				envoyURL: tc.listener(t).URL, noAgentPublisher: true,
			})
			created := postAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
			}
			attempt := queuedAttempt(t, database, decodeBody[model.Message](t, created).ID)
			if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != "no live session s1" {
				t.Fatalf("delivery with no publisher = %#v, want it failed with no live session s1", attempt)
			}
		})
	}
}

// The relay of an attempt that an intent of each build names sends for the earlier intent first, so
// it says that it made a send (model.IntentOutcome's Unsent) though the intent it was asked for sent
// nothing of its own. Where the attempt was sent before the relay read it, the relay made none.
func TestARelayOfAnAttemptTwoIntentsNameSaysWhetherItMadeASend(t *testing.T) {
	t.Parallel()
	const target = "session:s1"
	for _, row := range []struct {
		name   string
		before string
		sends  int
	}{
		{"the attempt waits", "", 1},
		{"the attempt was sent before", `update comment_deliveries set state = 'sent', envelope_id = 'sent-before' where comment_id = $1::uuid`, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			listener, sends := newMentionListener(t)
			_, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
			var post string
			if err := database.Pool.QueryRow(ctx, `
				insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'A post each build retried.', $1)
				returning id::text`, target).Scan(&post); err != nil {
				t.Fatalf("write the post: %v", err)
			}
			seedExec(t, database, "its waiting attempt", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1, 1, 'steer', 's1', 'pending', '{"kind":"user","id":"alice"}')`, post)
			for _, kind := range []string{model.IntentPostMessage, model.IntentPostComment} {
				seedExec(t, database, "the "+kind+" intent", `
					insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
					values ($1, $2::uuid, $3, 1, null, 'agent:s1', 0, 's1', 'direct', 'steer', false, $2::uuid::text || ':steer', null)`, kind, post, target)
			}
			if row.before != "" {
				seedExec(t, database, "the attempt's end", row.before, post)
			}
			asked, err := readDeliveryIntents(ctx, database.Pool, `post_id = $1::uuid and post_kind = 'comment'`, post)
			if err != nil || len(asked) != 1 {
				t.Fatalf("the comment intents of %s are %+v (%v), want one", post, asked, err)
			}
			outcome, err := served.background().RelayIntent(ctx, asked[0], nil, model.Fence{})
			if err != nil || !outcome.Settled || outcome.State != model.IntentSent {
				t.Fatalf("the relay answered %+v, %v; want the intent settled sent", outcome, err)
			}
			if sent := len(sends.sent()); sent != row.sends {
				t.Errorf("the relay made %d sends, want %d", sent, row.sends)
			}
			if outcome.Unsent != (row.sends == 0) {
				t.Errorf("the relay answered %+v after %d sends, saying it made none: %t", outcome, row.sends, outcome.Unsent)
			}
		})
	}
}
