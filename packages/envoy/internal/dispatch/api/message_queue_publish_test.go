package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// INFRA-3740: a targeted message to a session that neither the listener's registry nor its
// known-session store holds - its registry read answers 404 "no live session <id>", or its send
// does - is queued by Dispatch itself. Dispatch publishes on that session's own subject the
// envelope the listener's send route would have stored and records the attempt queued, as the
// listener's own queueing of a stopped session's message is recorded (delivery_queued_test.go).

// newFixedStartFake returns a fake clock that stands still until a test moves it, starting from a
// fixed moment. Use it for rows where nothing stamped from the clock is compared with the
// database's now(), so a test can name each armed deadline exactly without wall-clock drift.
func newFixedStartFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC))
}

// newTakeOverWindowServer starts a test server on a fixed-start fake clock with the production
// listenerTakeoverWindow, returning the fake beside newTestServer's results so callers of
// answerAfterTakeoverWindow and awaitBackoff always run the window those helpers expect.
func newTakeOverWindowServer(t testing.TB, options testServerOptions) (http.Handler, *store.Store, Deps, *clocktest.Fake) {
	t.Helper()
	fake := newFixedStartFake()
	options.clock = fake
	options.takeoverWindow = listenerTakeoverWindow
	handler, database, deps := newTestServer(t, options)
	return handler, database, deps, fake
}

// requireCreatedMessage fails t unless response is a 201 for a created message, and answers the
// message it holds: createIssueMessage's check, for a create run off the test goroutine.
func requireCreatedMessage(t *testing.T, response *httptest.ResponseRecorder) model.Message {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.Message](t, response)
}

// awaitBackoff waits until the sender's retry backoff for at is armed on fake, failing at once if
// answered delivers an early response inside listenerTakeoverWindow. Each backoff is at most
// takeoverMaxBackoff (2 s), strictly shorter than the listener client's 5 s CallWindow, and is
// armed only after the prior listener call has closed its response body and cancelled its
// CallWindow timer; waiting for the exact backoff moment and setting fake to it therefore never
// fires a CallWindow timer.
func awaitBackoff(
	t *testing.T,
	fake *clocktest.Fake,
	answered <-chan *httptest.ResponseRecorder,
	first, at time.Time,
) {
	t.Helper()
	testwait.Until(t, "the sender's wait before its next try, armed for "+at.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the request answered %d %s with the fake %v after its first try, before its try at %v, inside the take-over window of %v",
				response.Code, response.Body.String(), fake.Now().Sub(first), at.Sub(first), listenerTakeoverWindow)
		default:
		}
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
}

// answerAfterTakeoverWindow runs request on a goroutine of its own, moves fake through every
// backoff of listenerTakeoverWindow that the sender arms on a retryable failure, and returns the
// response once the window runs out. Its server comes from newTakeOverWindowServer, which sets
// listenerTakeoverWindow on fake.
func answerAfterTakeoverWindow(
	t *testing.T,
	fake *clocktest.Fake,
	request func() *httptest.ResponseRecorder,
) *httptest.ResponseRecorder {
	t.Helper()
	first := fake.Now()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- request()
	}()
	at, backoff, tries := first, takeoverFirstBackoff, 1
	for at.Sub(first)+backoff <= listenerTakeoverWindow {
		at = at.Add(backoff)
		awaitBackoff(t, fake, answered, first, at)
		fake.Set(at)
		backoff = min(2*backoff, takeoverMaxBackoff)
		tries++
	}
	return testwait.Receive(t, fmt.Sprintf("the request's answer after its %d tries in the take-over window", tries), answered)
}

// publishedBy answers each envelope the test server's own recorder holds, oldest first:
// newRegisteredTestServer gives every server one unless its test names another publisher or none.
func publishedBy(t *testing.T, deps Deps) []contracts.Envelope {
	t.Helper()
	recorder, ok := deps.AgentPublisher.(*AgentPublishRecorder)
	if !ok {
		t.Fatalf("the test server publishes through %T, not a recorder", deps.AgentPublisher)
	}
	var envelopes []contracts.Envelope
	for _, stored := range recorder.recorded() {
		envelopes = append(envelopes, stored.envelope)
	}
	return envelopes
}

// failingAgentPublisher refuses every publish, as a bus the server cannot reach does.
type failingAgentPublisher struct{ err error }

func (p failingAgentPublisher) PublishStoredAck(context.Context, string, contracts.Envelope, string) (contracts.StoredAck, error) {
	return contracts.StoredAck{}, p.err
}

// agentPublisherFunc is a publisher whose publish of an envelope answers the function's duplicate
// verdict and error, on whichever subject and under whichever stream id it is asked.
type agentPublisherFunc func(context.Context, contracts.Envelope) (bool, error)

func (p agentPublisherFunc) PublishStoredAck(ctx context.Context, _ string, envelope contracts.Envelope, _ string) (contracts.StoredAck, error) {
	duplicate, err := p(ctx, envelope)
	return contracts.StoredAck{Duplicate: duplicate}, err
}

// assertQueuedEnvelope fails t unless envelope is the one a send of attempt `attempt` of message
// in mode would have been stored as: on session's own subject, under the send's dedupe key, from
// Dispatch, carrying that attempt's frame.
func assertQueuedEnvelope(
	t *testing.T, envelope contracts.Envelope, session string, message model.Message, attempt int, mode string,
) {
	t.Helper()
	wantKey := contracts.AgentSendDedupeKey(session, message.ID+":"+mode)
	if envelope.Topic != contracts.LegacyAgentSubject(session) || envelope.DedupeKey != wantKey || envelope.Source != "dispatch" {
		t.Fatalf("queued envelope on %q under %q from %q, want %q under %q from dispatch",
			envelope.Topic, envelope.DedupeKey, envelope.Source, contracts.LegacyAgentSubject(session), wantKey)
	}
	frame := decodeDeliveryFrame(t, map[string]any{"payload": envelope.Payload})
	if frame.Event.Type != "message.created" || frame.Event.Payload.ID != message.ID ||
		frame.Delivery.Attempt != attempt || frame.Delivery.Mode != mode {
		t.Fatalf("queued frame = %s, want message %s's attempt %d in %s", envelope.Payload, message.ID, attempt, mode)
	}
}

// listenerSendBody is the body of a send Dispatch made to the listener, as its route reads it.
type listenerSendBody struct {
	TargetSession  string          `json:"target_session"`
	Source         string          `json:"source"`
	Message        string          `json:"message"`
	Payload        *string         `json:"payload"`
	IdempotencyKey string          `json:"idempotency_key"`
	Urgency        string          `json:"urgency"`
	ExpectsReply   json.RawMessage `json:"expects_reply"`
}

// storedBy is the envelope the listener's send route stores for body (cmd/listener sendHandler),
// with the ids and the time it mints fresh taken from got, so the two compare field by field.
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

// sendFindsNoSessionListener is a listener whose registry holds s1 live, taking every mode, and
// whose send answers 404 "no live session s1": the session's record went between the two reads.
// It records the body of every send it was asked.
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

	// Cross the sweep's minimum attempt age without waiting for, or changing, its claim lease.
	// The exiting sender must have made the attempt available by releasing its claim.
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
	if err := successor.resumeOwedDeliveries(store.WithSystemWork(ctx)); err != nil {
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
			handler, database, _ := newTestServer(t, testServerOptions{
				envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: takeoverFirstBackoff / 2,
				agentPublisher: failingAgentPublisher{err: fmt.Errorf("queue publish: %w", row.cutoff)},
			})
			message := requireCreatedMessage(t, postAgentMessage(t, handler, "ghost", map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
			}, "alice"))
			if got := messageAttempts(t, database, message.ID); len(got) != 1 || got[0].Attempt != 1 ||
				got[0].State != model.DeliveryStatePending || got[0].Error != nil || got[0].EnvelopeID != nil {
				t.Fatalf("stored attempts = %#v, want attempt 1 pending with no error or envelope", got)
			}
			var claimedAt *time.Time
			if err := database.Pool.QueryRow(t.Context(), `
				select claimed_at from message_deliveries where message_id = $1 and attempt = 1
			`, message.ID).Scan(&claimedAt); err != nil {
				t.Fatalf("read the attempt's claim: %v", err)
			}
			if claimedAt != nil {
				t.Fatalf("the pending attempt still has a claim at %s, want it released", claimedAt)
			}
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
		envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: takeoverFirstBackoff / 2,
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
	// The queued frame can reach the recipient before Dispatch gets a publish acknowledgement.
	// Commit its real reply before the cutoff comes back, so the release cannot match pending.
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

		// The same mode again is the same key, so the stream already holds that copy.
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
			handler, _, _, fake := newTakeOverWindowServer(t, testServerOptions{
				envoyURL: tc.listener(t).URL, noAgentPublisher: true,
			})
			created := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
				return postAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
			}
			attempt := decodeBody[model.Message](t, created).Deliveries
			if len(attempt) != 1 || attempt[0].State != "failed" || attempt[0].Error == nil ||
				*attempt[0].Error != "no live session s1" {
				t.Fatalf("delivery with no publisher = %#v, want it failed with no live session s1", attempt)
			}
		})
	}
}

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
		// The second read is the renew's, before it takes the claim again: the session answers
		// the attempt it was handed then.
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
	// The sender sleeps its first backoff after try 1; the move to its end starts the renew,
	// whose registry read is the stand-in's second.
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
	// A window shorter than the first backoff leaves one try, so the send held here is the last;
	// the unmoved fake keeps the listener client's five-second call window from ending the held send.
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

// The browser suite runs Dispatch with no NATS and reads what that process queued from the test
// hook, which lists each envelope as its session's subject would hold it. A process that
// publishes to the bus holds none to list and says so, and one without test hooks serves no such
// route.
func TestTheQueuedTestHookListsWhatThisProcessQueued(t *testing.T) {
	t.Parallel()
	live := false
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, _, fake := newTakeOverWindowServer(t, testServerOptions{
		envoyURL: listener.URL, testHooks: true,
	})
	created := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
		return postAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/messages/_test/queued", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("list queued messages: status=%d body=%s", read.Code, read.Body.String())
	}
	listed := decodeBody[queuedMessages](t, read).Queued
	if len(listed) != 1 || listed[0].Subject != contracts.LegacyAgentSubject("s1") ||
		listed[0].DedupeKey != contracts.AgentSendDedupeKey("s1", message.ID+":steer") || listed[0].Source != "dispatch" ||
		listed[0].PayloadSummary != "Restart the deploy." {
		t.Fatalf("queued messages = %#v, want the one Send queued on s1's subject under its send's key", listed)
	}
	if frame := decodeDeliveryFrame(t, map[string]any{"payload": listed[0].Payload}); frame.Event.Payload.ID != message.ID ||
		frame.Delivery.Attempt != 1 || frame.Delivery.Mode != "steer" {
		t.Fatalf("queued frame = %s, want attempt 1 of message %s in steer", listed[0].Payload, message.ID)
	}

	onTheBus, _, _ := newTestServer(t, testServerOptions{
		testHooks: true, agentPublisher: failingAgentPublisher{err: errors.New("unused")},
	})
	if refused := dispatchRequest(t, onTheBus, http.MethodGet, "/api/v1/messages/_test/queued", nil, "alice"); refused.Code != http.StatusNotFound ||
		responseCode(t, refused) != "QUEUED_ON_BUS" {
		t.Fatalf("list on a process that publishes to the bus: status=%d body=%s, want 404 QUEUED_ON_BUS",
			refused.Code, refused.Body.String())
	}
	withoutHooks, _, _ := newTestServer(t, testServerOptions{})
	if unmounted := dispatchRequest(t, withoutHooks, http.MethodGet, "/api/v1/messages/_test/queued", nil, "alice"); unmounted.Code != http.StatusNotFound {
		t.Fatalf("list without test hooks: status=%d body=%s, want 404", unmounted.Code, unmounted.Body.String())
	}
}
