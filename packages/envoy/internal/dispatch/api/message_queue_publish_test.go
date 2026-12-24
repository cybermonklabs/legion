package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
<<<<<<< ours
	"slices"
||||||| base
	"reflect"
	"slices"
	"strings"
=======
	"reflect"
	"strings"
>>>>>>> theirs
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

<<<<<<< ours
||||||| base
// A person's direct message to a session the listener's registry answers 404 for, and its
// known-session store does not hold either, is queued: Dispatch makes no send, publishes the
// message on the session's own subject once, and records the attempt queued with that envelope,
// in its row and in the receipt the conversation renders.
func TestATargetedMessageToASessionNoStoreHoldsIsQueuedByDispatch(t *testing.T) {
	t.Parallel()
	listener := stoppedAndLive(t)
	handler, database, deps, fake := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.url})

	created := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
		return postAgentMessage(t, handler, "ghost", map[string]any{
			"body": "Anyone there?\nThe deploy waits on you.", "delivery": "steer",
		}, "alice")
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to an unknown session: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "queued" ||
		message.Deliveries[0].Error != nil || message.Deliveries[0].SessionID != "ghost" {
		t.Fatalf("the answer's deliveries = %#v, want one queued attempt pinned to ghost", message.Deliveries)
	}
	published := publishedBy(t, deps)
	if len(published) != 1 {
		t.Fatalf("Dispatch published %d envelopes, want exactly one", len(published))
	}
	assertQueuedEnvelope(t, published[0], "ghost", message, 1, "steer")
	if published[0].PayloadSummary != "Anyone there?" || published[0].ExpectsReply != contracts.ExpectsReplyOptional {
		t.Fatalf("queued envelope summary %q, expects_reply %q, want the message's first line and optional",
			published[0].PayloadSummary, published[0].ExpectsReply)
	}
	attempts := messageAttempts(t, database, message.ID)
	if len(attempts) != 1 || attempts[0].State != "queued" || attempts[0].Duplicate ||
		attempts[0].EnvelopeID == nil || *attempts[0].EnvelopeID != published[0].EventID {
		t.Fatalf("the stored attempts = %#v, want one queued attempt naming the envelope %s", attempts, published[0].EventID)
	}
	if sends := listener.sentTo("ghost"); len(sends) != 0 {
		t.Fatalf("the listener took %d sends for a session it does not know, want none", len(sends))
	}
	if receipts := messageDeliveryReceiptRows(t, database, message.ID); len(receipts) != 1 ||
		receipts[0].State != "queued" {
		t.Fatalf("the delivery receipts = %#v, want one carrying queued", receipts)
	}
}

func TestDispatchDeliverySweepResumesAMessageLeftPendingAtExit(t *testing.T) {
	t.Parallel()
	listener := stoppedAndLive(t)
	handler, database, deps, exiting := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: takeoverFirstBackoff / 2,
	})
	exiting.natsExit.arm(time.Now().Add(-time.Second))

	response := postAgentMessage(t, handler, "ghost", map[string]any{
		"body": "Can you pick up the deploy?", "delivery": "steer",
	}, "alice")
	message := requireCreatedMessage(t, response)
	if got := message.Deliveries; len(got) != 1 || got[0].Attempt != 1 ||
		got[0].State != model.DeliveryStatePending || got[0].SessionID != "ghost" || got[0].Error != nil ||
		got[0].EnvelopeID != nil {
		t.Fatalf("the send at the cutoff answered %#v, want pending attempt 1 pinned to ghost with no envelope or error", got)
	}
	if got := messageDeliveryReceiptRows(t, database, message.ID); len(got) != 0 {
		t.Fatalf("receipts at the cutoff = %#v, want none", got)
	}
	if got := publishedBy(t, deps); len(got) != 0 {
		t.Fatalf("the publish started after the cutoff: %#v", got)
	}

	ctx := t.Context()
	aged, err := database.Pool.Exec(ctx, `
		update message_deliveries set created_at = now() - `+model.DeliveryClaimLapseInterval+` - interval '1 second'
		where message_id = $1 and attempt = 1 and state = 'pending' and claimed_at is null
	`, message.ID)
	if err != nil {
		t.Fatalf("age the pending attempt for the sweep: %v", err)
	}
	if aged.RowsAffected() != 1 {
		t.Fatal("the exiting sender did not leave attempt 1 pending with its claim released")
	}
	successor := register(http.NewServeMux(), ctx, deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, successor) })
	if err := successor.resumeOwedDeliveries(ctx); err != nil {
		t.Fatalf("sweep the attempt the exiting sender left: %v", err)
	}

	published := publishedBy(t, deps)
	if len(published) != 1 {
		t.Fatalf("the successor published %d envelopes, want one", len(published))
	}
	assertQueuedEnvelope(t, published[0], "ghost", message, 1, "steer")
	if got := published[0]; got.PayloadSummary != message.Body || got.ExpectsReply != contracts.ExpectsReplyOptional {
		t.Fatalf("queued envelope summary %q, expects_reply %q; want %q and optional", got.PayloadSummary, got.ExpectsReply, message.Body)
	}
	if got := messageAttempts(t, database, message.ID); len(got) != 1 || got[0].Attempt != 1 ||
		got[0].State != model.DeliveryStateQueued || got[0].SessionID != "ghost" || got[0].Error != nil ||
		got[0].Duplicate || got[0].EnvelopeID == nil || *got[0].EnvelopeID != published[0].EventID {
		t.Fatalf("the sweep stored %#v, want attempt 1 queued for ghost with envelope %s", got, published[0].EventID)
	}
	if got := messageDeliveryReceiptRows(t, database, message.ID); len(got) != 1 ||
		got[0].Attempt != 1 || got[0].State != model.DeliveryStateQueued {
		t.Fatalf("receipts after the sweep = %#v, want one for attempt 1 queued", got)
	}
}

=======
// A person's direct message to a session the listener's registry answers 404 for, and its
// known-session store does not hold either, is queued: Dispatch makes no send, publishes the
// message on the session's own subject once, and records the attempt queued with that envelope,
// in its row and in the receipt the conversation renders.
func TestATargetedMessageToASessionNoStoreHoldsIsQueuedByDispatch(t *testing.T) {
	t.Parallel()
	listener := stoppedAndLive(t)
	handler, database, deps := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.url})

	created := postAgentMessage(t, handler, "ghost", map[string]any{
		"body": "Anyone there?\nThe deploy waits on you.", "delivery": "steer",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to an unknown session: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)
	if settled := queuedAttempt(t, database, message.ID); settled.State != "queued" ||
		settled.Error != nil || settled.SessionID != "ghost" {
		t.Fatalf("the settled attempt = %#v, want one queued attempt pinned to ghost", settled)
	}
	published := publishedBy(t, deps)
	if len(published) != 1 {
		t.Fatalf("Dispatch published %d envelopes, want exactly one", len(published))
	}
	assertQueuedEnvelope(t, published[0], "ghost", message, 1, "steer")
	if published[0].PayloadSummary != "Anyone there?" || published[0].ExpectsReply != contracts.ExpectsReplyOptional {
		t.Fatalf("queued envelope summary %q, expects_reply %q, want the message's first line and optional",
			published[0].PayloadSummary, published[0].ExpectsReply)
	}
	attempts := messageAttempts(t, database, message.ID)
	if len(attempts) != 1 || attempts[0].State != "queued" || attempts[0].Duplicate ||
		attempts[0].EnvelopeID == nil || *attempts[0].EnvelopeID != published[0].EventID {
		t.Fatalf("the stored attempts = %#v, want one queued attempt naming the envelope %s", attempts, published[0].EventID)
	}
	if sends := listener.sentTo("ghost"); len(sends) != 0 {
		t.Fatalf("the listener took %d sends for a session it does not know, want none", len(sends))
	}
	if receipts := messageDeliveryReceiptRows(t, database, message.ID); len(receipts) != 1 ||
		receipts[0].State != "queued" {
		t.Fatalf("the delivery receipts = %#v, want one carrying queued", receipts)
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
		select `+model.DeliveryClaimFreeSQL+` from message_deliveries where message_id = $1 and attempt = 1
	`, messageID).Scan(&claimFree); err != nil {
		t.Fatalf("read the claim of message %s's attempt 1: %v", messageID, err)
	}
	if claimFree {
		t.Fatalf("message %s's pending attempt 1 is claim-free, so an older build's sender may take it; want the relay's claim kept", messageID)
	}
}

// A message the exiting process's relay could not queue before the exit deadline is left pending
// with its delivery intent, and the next process's relay queues it under the same key: one
// publish, the attempt queued with its envelope, and one receipt.
func TestASuccessorsRelayQueuesAMessageTheExitingProcessLeftPending(t *testing.T) {
	t.Parallel()
	listener := stoppedAndLive(t)
	handler, database, deps, exiting := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: shortTakeoverWindow,
	})
	exiting.natsExit.arm(time.Now().Add(-time.Second))

	response := postAgentMessage(t, handler, "ghost", map[string]any{
		"body": "Can you pick up the deploy?", "delivery": "steer",
	}, "alice")
	message := requireCreatedMessage(t, response)
	if err := relayOnce(t, exiting, database, message.ID); !errors.Is(err, errQueuedPublishNotStartedAtExit) {
		t.Fatalf("the exiting process's relay answered %v, want the exit cutoff %v", err, errQueuedPublishNotStartedAtExit)
	}
	if got := messageAttempts(t, database, message.ID); len(got) != 1 || got[0].Attempt != 1 ||
		got[0].State != model.DeliveryStatePending || got[0].SessionID != "ghost" || got[0].Error != nil ||
		got[0].EnvelopeID != nil {
		t.Fatalf("the try at the cutoff left %#v, want pending attempt 1 pinned to ghost with no envelope or error", got)
	}
	requireIntentPendingAndClaimed(t, database, message.ID)
	if got := messageDeliveryReceiptRows(t, database, message.ID); len(got) != 0 {
		t.Fatalf("receipts at the cutoff = %#v, want none", got)
	}
	if got := publishedBy(t, deps); len(got) != 0 {
		t.Fatalf("the publish started after the cutoff: %#v", got)
	}

	ctx := t.Context()
	successor := register(http.NewServeMux(), ctx, deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, successor) })
	if err := relayOnce(t, successor, database, message.ID); err != nil {
		t.Fatalf("the successor's relay of the attempt the exiting process left: %v", err)
	}

	published := publishedBy(t, deps)
	if len(published) != 1 {
		t.Fatalf("the successor published %d envelopes, want one", len(published))
	}
	assertQueuedEnvelope(t, published[0], "ghost", message, 1, "steer")
	if got := published[0]; got.PayloadSummary != message.Body || got.ExpectsReply != contracts.ExpectsReplyOptional {
		t.Fatalf("queued envelope summary %q, expects_reply %q; want %q and optional", got.PayloadSummary, got.ExpectsReply, message.Body)
	}
	if got := messageAttempts(t, database, message.ID); len(got) != 1 || got[0].Attempt != 1 ||
		got[0].State != model.DeliveryStateQueued || got[0].SessionID != "ghost" || got[0].Error != nil ||
		got[0].Duplicate || got[0].EnvelopeID == nil || *got[0].EnvelopeID != published[0].EventID {
		t.Fatalf("the successor's relay stored %#v, want attempt 1 queued for ghost with envelope %s", got, published[0].EventID)
	}
	if got := messageDeliveryReceiptRows(t, database, message.ID); len(got) != 1 ||
		got[0].Attempt != 1 || got[0].State != model.DeliveryStateQueued {
		t.Fatalf("receipts after the successor's relay = %#v, want one for attempt 1 queued", got)
	}
}

>>>>>>> theirs
func TestDispatchQueuedPublishWrappedCutoffLeavesAttemptPending(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		cutoff error
	}{
		{"not started", errQueuedPublishNotStartedAtExit},
		{"wait ended", errQueuedPublishWaitAtExit},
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
			if err := relayOnce(t, served, database, message.ID); !errors.Is(err, row.cutoff) {
				t.Fatalf("the relay's try answered %v, want the cutoff %v", err, row.cutoff)
			}
			if got := messageAttempts(t, database, message.ID); len(got) != 1 || got[0].Attempt != 1 ||
				got[0].State != model.DeliveryStatePending || got[0].Error != nil || got[0].EnvelopeID != nil {
				t.Fatalf("stored attempts = %#v, want attempt 1 pending with no error or envelope", got)
			}
			requireIntentPendingAndClaimed(t, database, message.ID)
			if receipts := messageDeliveryReceiptRows(t, database, message.ID); len(receipts) != 0 {
				t.Fatalf("delivery receipts = %#v, want none for the pending attempt", receipts)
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
	issue := createInteractionIssue(t, handler, "TEST", "A reply before the queued publish cutoff", "before")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Can you pick up the deploy?", "target": "session:ghost", "delivery": "steer",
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

<<<<<<< ours
||||||| base
// A send the registry let through and the listener answered 404 is the same fact as the registry's
// own 404, so it is queued too, as the very envelope the listener's route would have stored had
// it held the record, and a repeat under the same key is the duplicate the stream reports rather
// than a second copy. A publish that fails queues nothing: the attempt fails with the publish's
// own error after the listener's, so the person can retry it.
func TestATargetedMessageWhoseSendFindsNoLiveSessionIsQueuedByDispatch(t *testing.T) {
	t.Parallel()
	t.Run("queued as the envelope the send would have stored", func(t *testing.T) {
		listener, sends := sendFindsNoSessionListener(t)
		handler, _, deps, fake := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.URL})
		issue := createInteractionIssue(t, handler, "TEST", "A send that finds no session", "before")

		created := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
				"body": "Can this ship?\nThe canary is green.", "target": "session:s1", "delivery": "btw", "urgency": "high",
			}, "alice")
		})
		message := requireCreatedMessage(t, created)
		attempt := message.Deliveries
		if len(attempt) != 1 || attempt[0].State != "queued" || attempt[0].Error != nil || attempt[0].SessionID != "s1" {
			t.Fatalf("delivery whose send was answered 404 = %#v, want it queued for s1 with no error", attempt)
		}
		published := publishedBy(t, deps)
		asked := sends()
		if len(published) != 1 || len(asked) == 0 {
			t.Fatalf("published %d envelopes after %d sends, want one after the sends the listener refused",
				len(published), len(asked))
		}
		assertQueuedEnvelope(t, published[0], "s1", message, 1, "btw")
		if want := asked[len(asked)-1].storedBy(t, published[0]); !reflect.DeepEqual(published[0], want) {
			t.Fatalf("queued envelope = %#v, want the one the listener stores for Dispatch's own send %#v", published[0], want)
		}
		if attempt[0].EnvelopeID == nil || *attempt[0].EnvelopeID != published[0].EventID || attempt[0].Duplicate {
			t.Fatalf("queued attempt names envelope %v (duplicate %v), want the published envelope %s",
				attempt[0].EnvelopeID, attempt[0].Duplicate, published[0].EventID)
		}

		retry := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
				map[string]any{"delivery": "btw"}, "alice")
		})
		if retry.Code != http.StatusCreated {
			t.Fatalf("same-mode retry: status=%d body=%s", retry.Code, retry.Body.String())
		}
		repeated := decodeBody[model.MessageDelivery](t, retry)
		if repeated.Attempt != 2 || repeated.State != "queued" || !repeated.Duplicate || repeated.EnvelopeID != nil {
			t.Fatalf("same-mode retry = %#v, want attempt 2 queued as a duplicate naming no envelope", repeated)
		}
		if got := len(publishedBy(t, deps)); got != 1 {
			t.Fatalf("the recorder holds %d envelopes after a repeat, want the one", got)
		}
	})

	t.Run("a publish that fails settles failed with both reasons", func(t *testing.T) {
		listener, _ := sendFindsNoSessionListener(t)
		refusal := errors.New("nats: no responders available for request")
		handler, _, _, fake := newTakeOverWindowServer(t, testServerOptions{
			envoyURL: listener.URL, agentPublisher: failingAgentPublisher{err: refusal},
		})
		issue := createInteractionIssue(t, handler, "TEST", "A queue that fails", "before")

		created := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
				"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
			}, "alice")
		})
		message := requireCreatedMessage(t, created)
		attempt := message.Deliveries
		if len(attempt) != 1 || attempt[0].State != "failed" || attempt[0].Error == nil ||
			!strings.HasPrefix(*attempt[0].Error, "no live session s1") ||
			!strings.Contains(*attempt[0].Error, refusal.Error()) || attempt[0].EnvelopeID != nil {
			t.Fatalf("delivery whose publish failed = %#v, want it failed naming no live session and the publish's error", attempt)
		}
	})
}

=======
// A send the registry let through and the listener answered 404 is the same fact as the registry's
// own 404, so it is queued too, as the very envelope the listener's route would have stored had
// it held the record, and a repeat under the same key is the duplicate the stream reports rather
// than a second copy. A publish that fails queues nothing: the attempt fails with the publish's
// own error after the listener's, so the person can retry it.
func TestATargetedMessageWhoseSendFindsNoLiveSessionIsQueuedByDispatch(t *testing.T) {
	t.Parallel()
	t.Run("queued as the envelope the send would have stored", func(t *testing.T) {
		listener, sends := sendFindsNoSessionListener(t)
		handler, database, deps := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.URL, relay: true})
		issue := createInteractionIssue(t, handler, "TEST", "A send that finds no session", "before")

		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": "Can this ship?\nThe canary is green.", "target": "session:s1", "delivery": "btw", "urgency": "high",
		}, "alice")
		message := requireCreatedMessage(t, created)
		attempt := queuedAttempt(t, database, message.ID)
		if attempt.State != "queued" || attempt.Error != nil || attempt.SessionID != "s1" {
			t.Fatalf("delivery whose send was answered 404 = %#v, want it queued for s1 with no error", attempt)
		}
		published := publishedBy(t, deps)
		asked := sends()
		if len(published) != 1 || len(asked) == 0 {
			t.Fatalf("published %d envelopes after %d sends, want one after the sends the listener refused",
				len(published), len(asked))
		}
		assertQueuedEnvelope(t, published[0], "s1", message, 1, "btw")
		if want := asked[len(asked)-1].storedBy(t, published[0]); !reflect.DeepEqual(published[0], want) {
			t.Fatalf("queued envelope = %#v, want the one the listener stores for Dispatch's own send %#v", published[0], want)
		}
		if attempt.EnvelopeID == nil || *attempt.EnvelopeID != published[0].EventID || attempt.Duplicate {
			t.Fatalf("queued attempt names envelope %v (duplicate %v), want the published envelope %s",
				attempt.EnvelopeID, attempt.Duplicate, published[0].EventID)
		}

		retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
			map[string]any{"delivery": "btw"}, "alice")
		if retry.Code != http.StatusCreated {
			t.Fatalf("same-mode retry: status=%d body=%s", retry.Code, retry.Body.String())
		}
		if repeated := decodeBody[model.MessageDelivery](t, retry); repeated.Attempt != 2 {
			t.Fatalf("same-mode retry = %#v, want its own attempt 2", repeated)
		}
		relayOutOfItsRetries(t, database, message.ID)
		repeated := settledMessageDelivery(t, database, message.ID, 2)
		if repeated.State != "queued" || !repeated.Duplicate || repeated.EnvelopeID != nil {
			t.Fatalf("same-mode retry = %#v, want attempt 2 queued as a duplicate naming no envelope", repeated)
		}
		if got := len(publishedBy(t, deps)); got != 1 {
			t.Fatalf("the recorder holds %d envelopes after a repeat, want the one", got)
		}
	})

	t.Run("a publish that fails settles failed with both reasons", func(t *testing.T) {
		listener, _ := sendFindsNoSessionListener(t)
		refusal := errors.New("nats: no responders available for request")
		handler, database, _ := newTakeOverWindowServer(t, testServerOptions{
			envoyURL: listener.URL, agentPublisher: failingAgentPublisher{err: refusal}, relay: true,
		})
		issue := createInteractionIssue(t, handler, "TEST", "A queue that fails", "before")

		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
		}, "alice")
		message := requireCreatedMessage(t, created)
		attempt := queuedAttempt(t, database, message.ID)
		if attempt.State != "failed" || attempt.Error == nil ||
			!strings.HasPrefix(*attempt.Error, "no live session s1") ||
			!strings.Contains(*attempt.Error, refusal.Error()) || attempt.EnvelopeID != nil {
			t.Fatalf("delivery whose publish failed = %#v, want it failed naming no live session and the publish's error", attempt)
		}
	})
}

>>>>>>> theirs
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
<<<<<<< ours
||||||| base

// Dispatch queues a message only on the subject of the session its target names. A listener that
// answers the read of s1 with another session's record puts that session on the attempt, whether
// the record reads gone or the send to it then finds none; queued, the message would go onto that
// other session's subject. So it is not queued, and the attempt settles failed with the answer.
func TestATargetedMessageWhoseAttemptNamesAnotherSessionIsNotQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		registry string
	}{
		{name: "the read answers another session gone",
			registry: `{"session_id":"s2","title":"planner","state":"gone","capabilities":["aside","btw","steer"]}`},
		{name: "the read answers another session whose send finds none",
			registry: `{"session_id":"s2","title":"planner","capabilities":["aside","btw","steer"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
					_, _ = w.Write([]byte(tc.registry))
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session s2","state":"gone"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"not found"}`))
				}
			}))
			testcleanup.Add(t, listener.Close)
			handler, _, deps, fake := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.URL})

			created := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
				return postAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
			}
			attempt := decodeBody[model.Message](t, created).Deliveries
			if len(attempt) != 1 || attempt[0].State != "failed" || attempt[0].Error == nil ||
				*attempt[0].Error != "no live session s2" {
				t.Fatalf("delivery whose attempt names s2 = %#v, want it failed with the listener's answer", attempt)
			}
			if published := publishedBy(t, deps); len(published) != 0 {
				t.Fatalf("published %#v for a message to s1, want nothing: the attempt names another session", published)
			}
		})
	}
}

// A sender queues a message only while it still holds the attempt. Here the session answers the
// attempt inside the sender's renew, on the renew's own read of the registry, after the renew
// began and before it takes the claim again, so the renew finds the attempt no longer its own: it
// publishes nothing, since the session already has the message, and the attempt reads as the
// session's answer made it. The server runs production's take-over window on a fake the test
// moves to the sender's first backoff, which is where the renew begins.
func TestATargetedMessageAnsweredBetweenItsTriesIsNotQueued(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	var database *store.Store
	var mu sync.Mutex
	var reads int
	var replied *httptest.ResponseRecorder
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/s1" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if reads++; reads == 2 {
			var messageID string
			if err := database.Pool.QueryRow(context.Background(), `
				select message_id::text from message_deliveries where session_id = 's1' and state = 'pending'
			`).Scan(&messageID); err != nil {
				t.Errorf("read the attempt the session was handed: %v", err)
			} else {
				replied = bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Already on it.",
				})
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
	}))
	testcleanup.Add(t, listener.Close)
	var deps Deps
	var fake *clocktest.Fake
	handler, database, deps, fake = newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.URL})

	first := fake.Now()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- postAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
	}()
	nextTry := first.Add(takeoverFirstBackoff)
	awaitBackoff(t, fake, answered, first, nextTry)
	fake.Set(nextTry)

	created := testwait.Receive(t, "the message's answer once the session replied inside its renew", answered)
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
	}
	mu.Lock()
	reply := replied
	mu.Unlock()
	if reply == nil || reply.Code != http.StatusCreated {
		t.Fatalf("the session's answer between the tries = %v, want it posted", reply)
	}
	attempt := decodeBody[model.Message](t, created).Deliveries
	if len(attempt) != 1 || attempt[0].State != "sent" || attempt[0].ReplyID == nil {
		t.Fatalf("delivery the session answered between its tries = %#v, want it sent with the answer", attempt)
	}
	if published := publishedBy(t, deps); len(published) != 0 {
		t.Fatalf("published %d envelopes for an attempt its session already answered, want none", len(published))
	}
}

// A sender re-checks its claim immediately before it queues, as it does before each try. Here the
// message's author deletes it while its one try waits on the listener, whose send then answers
// that it holds no live session for s1. The delete settled the attempt meanwhile, so the sender
// publishes nothing - a copy queued now would hold the deleted body for s1 to read when it
// registers again - and the attempt reads as the delete left it, with the one receipt the delete
// appended.
func TestATargetedMessageDeletedDuringItsLastTryIsNotQueued(t *testing.T) {
	t.Parallel()
	landed := make(chan string, 1)
	release := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var body listenerSendBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the listener send: %v", err)
			}
			select {
			case landed <- body.IdempotencyKey:
			default:
			}
			<-release
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, deps := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: newFixedStartFake(), takeoverWindow: time.Nanosecond,
	})
	answerSend := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, answerSend)
	issue := createInteractionIssue(t, handler, "TEST", "A message deleted during its last try", "before")

	created := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		created <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": "The text its author withdraws.", "target": "session:s1", "delivery": "btw",
		}, "alice")
	}()
	key := testwait.Receive(t, "the message's send at the listener", landed)
	messageID, _, _ := strings.Cut(key, ":")
	deleteIssueMessage(t, handler, messageID, "alice")
	answerSend()

	if answer := testwait.Receive(t, "the message's answer once its held send was answered", created); answer.Code != http.StatusCreated {
		t.Fatalf("the message: status=%d body=%s", answer.Code, answer.Body.String())
	}
	if published := publishedBy(t, deps); len(published) != 0 {
		t.Fatalf("published %d envelopes for a message deleted during its last try, want none: the queued copy "+
			"holds the body the delete withdrew", len(published))
	}
	if attempts := messageAttempts(t, database, messageID); len(attempts) != 1 ||
		attempts[0].State != model.DeliveryStateFailed || deref(attempts[0].Error) != endedByThePostsDelete ||
		attempts[0].EnvelopeID != nil {
		t.Fatalf("the stored attempts = %#v, want attempt 1 failed %q as the delete left it", attempts, endedByThePostsDelete)
	}
	if receipts := messageDeliveryReceiptRows(t, database, messageID); len(receipts) != 1 ||
		receipts[0] != (deliveryReceipt{Attempt: 1, State: model.DeliveryStateFailed}) {
		t.Fatalf("the delivery receipts = %#v, want the one failed receipt the delete appended", receipts)
	}
}

// A message to a role keeps its failure when the role's holder is gone: the role names no session
// to queue for, and a session that held the role once is not where a role's message goes. That
// holds when the role read refuses for a holder that is gone, and when it named a holder whose
// send then found no live session.
func TestAMessageToARoleWhoseHolderIsGoneStillFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		waitsOutTakeover bool
		role             func(w http.ResponseWriter)
	}{
		{name: "the role read finds its holder gone", waitsOutTakeover: false, role: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"role legion-planner holder s1 lapsed; claim retained",` +
				`"reason":"holder_lapsed","holder":"s1","holder_state":"gone","claim_released":false}`))
		}},
		{name: "the holder's send finds no live session", waitsOutTakeover: true, role: func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"role":"legion-planner","holder":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/legion-planner":
					tc.role(w)
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
				}
			}))
			testcleanup.Add(t, listener.Close)
			handler, _, deps, fake := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.URL})
			issue := createInteractionIssue(t, handler, "TEST", "A role whose holder is gone", "before")

			send := func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
					"body": "Who is planning?", "target": "role:legion-planner", "delivery": "steer",
				}, "alice")
			}
			var created *httptest.ResponseRecorder
			if tc.waitsOutTakeover {
				created = answerAfterTakeoverWindow(t, fake, send)
			} else {
				testwait.Returns(t, "the message's answer when the role read finds its holder gone", func() {
					created = send()
				})
			}
			message := requireCreatedMessage(t, created)
			if got := message.Deliveries; len(got) != 1 || got[0].State != "failed" || got[0].Error == nil {
				t.Fatalf("delivery to a role whose holder is gone = %#v, want it failed", got)
			}
			if published := publishedBy(t, deps); len(published) != 0 {
				t.Fatalf("published %d envelopes for a role's message, want none", len(published))
			}
		})
	}
}

// A model or thinking switch asks for a session running now on every send of it, so it is never
// stored for a session that is not running: one no store of the listener's holds keeps its
// failure, and Dispatch publishes nothing for it.
func TestASwitchToASessionNoStoreHoldsIsNotQueued(t *testing.T) {
	t.Parallel()
	listener := stoppedAndLive(t)
	handler, database, deps, fake := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.url})

	created := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
		return postAgentMessage(t, handler, "ghost", map[string]any{
			"body": "/model claude-opus", "delivery": "steer", "connected_only": true,
		}, "alice")
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("the switch: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)
	attempts := messageAttempts(t, database, message.ID)
	if len(attempts) != 1 || attempts[0].State != "failed" || attempts[0].Error == nil ||
		*attempts[0].Error != "no live session ghost" {
		t.Fatalf("the switch's attempts = %#v, want one failed attempt reading \"no live session ghost\"", attempts)
	}
	if published := publishedBy(t, deps); len(published) != 0 {
		t.Fatalf("published %d envelopes for a switch, want none", len(published))
	}
}
=======

// Dispatch queues a message only on the subject of the session its target names. A listener that
// answers the read of s1 with another session's record puts that session on the attempt, whether
// the record reads gone or the send to it then finds none; queued, the message would go onto that
// other session's subject. So it is not queued, and the attempt settles failed with the answer.
func TestATargetedMessageWhoseAttemptNamesAnotherSessionIsNotQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		registry string
	}{
		{name: "the read answers another session gone",
			registry: `{"session_id":"s2","title":"planner","state":"gone","capabilities":["aside","btw","steer"]}`},
		{name: "the read answers another session whose send finds none",
			registry: `{"session_id":"s2","title":"planner","capabilities":["aside","btw","steer"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
					_, _ = w.Write([]byte(tc.registry))
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session s2","state":"gone"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"not found"}`))
				}
			}))
			testcleanup.Add(t, listener.Close)
			handler, database, deps := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.URL})

			created := postAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
			}
			attempt := queuedAttempt(t, database, decodeBody[model.Message](t, created).ID)
			if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != "no live session s2" {
				t.Fatalf("delivery whose attempt names s2 = %#v, want it failed with the listener's answer", attempt)
			}
			if published := publishedBy(t, deps); len(published) != 0 {
				t.Fatalf("published %#v for a message to s1, want nothing: the attempt names another session", published)
			}
		})
	}
}

// A sender queues a message only while it still holds the attempt. Here the session answers the
// attempt inside the relay's renew, on the renew's own read of the registry, after the renew
// began and before it takes the claim again, so the renew finds the attempt no longer its own: it
// publishes nothing, since the session already has the message, and the attempt reads as the
// session's answer made it. The server runs production's take-over window, so the relay's second
// try, after its first backoff, is where the renew begins.
func TestATargetedMessageAnsweredBetweenItsTriesIsNotQueued(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	var database *store.Store
	var mu sync.Mutex
	var reads int
	var replied *httptest.ResponseRecorder
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/s1" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if reads++; reads == 2 {
			var messageID string
			if err := database.Pool.QueryRow(context.Background(), `
				select message_id::text from message_deliveries where session_id = 's1' and state = 'pending'
			`).Scan(&messageID); err != nil {
				t.Errorf("read the attempt the session was handed: %v", err)
			} else {
				replied = bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Already on it.",
				})
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
	}))
	testcleanup.Add(t, listener.Close)
	var deps Deps
	handler, database, deps = newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.URL})

	created := postAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
	}
	settled := settledMessageDelivery(t, database, decodeBody[model.Message](t, created).ID, 1)
	mu.Lock()
	reply := replied
	mu.Unlock()
	if reply == nil || reply.Code != http.StatusCreated {
		t.Fatalf("the session's answer between the tries = %v, want it posted", reply)
	}
	if settled.State != "sent" || settled.ReplyID == nil {
		t.Fatalf("delivery the session answered between its tries = %#v, want it sent with the answer", settled)
	}
	if published := publishedBy(t, deps); len(published) != 0 {
		t.Fatalf("published %d envelopes for an attempt its session already answered, want none", len(published))
	}
}

// A sender re-checks its claim immediately before it queues, as it does before each try. Here the
// message's author deletes it while its one try waits on the listener, whose send then answers
// that it holds no live session for s1. The delete settled the attempt meanwhile, so the sender
// publishes nothing - a copy queued now would hold the deleted body for s1 to read when it
// registers again - and the attempt reads as the delete left it, with the one receipt the delete
// appended.
func TestATargetedMessageDeletedDuringItsLastTryIsNotQueued(t *testing.T) {
	t.Parallel()
	landed := make(chan string, 1)
	release := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var body listenerSendBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the listener send: %v", err)
			}
			select {
			case landed <- body.IdempotencyKey:
			default:
			}
			<-release
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, deps := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: newFixedStartFake(), takeoverWindow: time.Nanosecond, relay: true,
	})
	answerSend := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, answerSend)
	issue := createInteractionIssue(t, handler, "TEST", "A message deleted during its last try", "before")

	created := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		created <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": "The text its author withdraws.", "target": "session:s1", "delivery": "btw",
		}, "alice")
	}()
	key := testwait.Receive(t, "the message's send at the listener", landed)
	messageID, _, _ := strings.Cut(key, ":")
	deleteIssueMessage(t, handler, messageID, "alice")
	answerSend()

	if answer := testwait.Receive(t, "the message's answer once its held send was answered", created); answer.Code != http.StatusCreated {
		t.Fatalf("the message: status=%d body=%s", answer.Code, answer.Body.String())
	}
	if published := publishedBy(t, deps); len(published) != 0 {
		t.Fatalf("published %d envelopes for a message deleted during its last try, want none: the queued copy "+
			"holds the body the delete withdrew", len(published))
	}
	if attempts := messageAttempts(t, database, messageID); len(attempts) != 1 ||
		attempts[0].State != model.DeliveryStateFailed || deref(attempts[0].Error) != endedByThePostsDelete ||
		attempts[0].EnvelopeID != nil {
		t.Fatalf("the stored attempts = %#v, want attempt 1 failed %q as the delete left it", attempts, endedByThePostsDelete)
	}
	if receipts := messageDeliveryReceiptRows(t, database, messageID); len(receipts) != 1 ||
		receipts[0] != (deliveryReceipt{Attempt: 1, State: model.DeliveryStateFailed}) {
		t.Fatalf("the delivery receipts = %#v, want the one failed receipt the delete appended", receipts)
	}
}

// A message to a role keeps its failure when the role's holder is gone: the role names no session
// to queue for, and a session that held the role once is not where a role's message goes. That
// holds when the role read refuses for a holder that is gone, and when it named a holder whose
// send then found no live session.
func TestAMessageToARoleWhoseHolderIsGoneStillFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		waitsOutTakeover bool
		role             func(w http.ResponseWriter)
	}{
		{name: "the role read finds its holder gone", waitsOutTakeover: false, role: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"role legion-planner holder s1 lapsed; claim retained",` +
				`"reason":"holder_lapsed","holder":"s1","holder_state":"gone","claim_released":false}`))
		}},
		{name: "the holder's send finds no live session", waitsOutTakeover: true, role: func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"role":"legion-planner","holder":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/legion-planner":
					tc.role(w)
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
				}
			}))
			testcleanup.Add(t, listener.Close)
			handler, database, deps := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.URL})
			issue := createInteractionIssue(t, handler, "TEST", "A role whose holder is gone", "before")

			var created *httptest.ResponseRecorder
			testwait.Returns(t, "the message's answer for a role whose holder is gone", func() {
				created = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
					"body": "Who is planning?", "target": "role:legion-planner", "delivery": "steer",
				}, "alice")
			})
			message := requireCreatedMessage(t, created)
			attempt := queuedAttempt(t, database, message.ID)
			if attempt.State != "failed" || attempt.Error == nil {
				t.Fatalf("delivery to a role whose holder is gone = %#v, want it failed", attempt)
			}
			if published := publishedBy(t, deps); len(published) != 0 {
				t.Fatalf("published %d envelopes for a role's message, want none", len(published))
			}
		})
	}
}

// A model or thinking switch asks for a session running now on every send of it, so it is never
// stored for a session that is not running: one no store of the listener's holds keeps its
// failure, and Dispatch publishes nothing for it.
func TestASwitchToASessionNoStoreHoldsIsNotQueued(t *testing.T) {
	t.Parallel()
	listener := stoppedAndLive(t)
	handler, database, deps := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.url})

	created := postAgentMessage(t, handler, "ghost", map[string]any{
		"body": "/model claude-opus", "delivery": "steer", "connected_only": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("the switch: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)
	if settled := queuedAttempt(t, database, message.ID); settled.State != "failed" || settled.Error == nil ||
		*settled.Error != "no live session ghost" {
		t.Fatalf("the switch's attempt = %#v, want one failed attempt reading \"no live session ghost\"", settled)
	}
	if published := publishedBy(t, deps); len(published) != 0 {
		t.Fatalf("published %d envelopes for a switch, want none", len(published))
	}
}
>>>>>>> theirs
