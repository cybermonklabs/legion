package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A role send whose window ends after a forward the stream may hold is answered the 503 with
// Retry-After: 1 and code maybe_stored (roleSend.windowEnded, maybeStored), never the 504
// delivery_failed that tells its sender nothing was stored. The forward that may be held is kept
// across the send's passes (roleSend.unacknowledged), so a later forward that stored nothing does
// not turn the answer back into the 504:
//   - "unanswered, then nothing stored": the first forward went out and nothing answered it
//     (bus.ErrUnacknowledged, as a forward's Wait ends at its deadline), and the second was
//     answered that no stream took it (the server's no-responders). The window ends while the
//     second is in flight, so the send answers after its last pass (sendToRole's end). The 503 is
//     the bus-unanswered one, recorded bus_unavailable, whose error carries the first forward's.
//   - "unanswered, then no time left": the first forward went out unanswered, and the next pass
//     finds no time left for a forward (forwardWindow), so it answers before it forwards.
//   - "in process, then nothing stored": the first forward ended while an earlier forward under
//     its Nats-Msg-Id was in process, which the stream may yet store, and the second stored
//     nothing: the 503 under earlierAttemptInProcessPrefix with the first forward's error,
//     recorded earlier_attempt_in_process.
//   - "nothing stored": no forward may be held, and the send is the 504 delivery_failed.
//   - "in process, then unanswered" and "unanswered, then in process": the last forward the stream
//     may hold decides the answer, so the first is the bus-unanswered 503 carrying the second
//     forward's error and the second is the 503 under earlierAttemptInProcessPrefix with it.
//
// The route runs as main wires it, with its bounds held (publishDeps), and each forward is a
// stand-in that answers as the bus's forward does. The window is the request's: the row ends the
// request once the send has made its second forward, or the request reports its deadline passed
// once the first forward has ended (windowMaybeStoredPassing).
//
// The controls: sendToRole keeping a forward that ended in process for its own pass alone, apart
// from unacknowledged, answers "in process, then nothing stored" the 504 delivery_failed;
// sendToRole keeping no forward that went out unacknowledged answers both "unanswered" rows so; and
// sendToRole keeping a forward that ended in process over a later one that went out
// unacknowledged, as an in-process record of its own that wins whatever came after did, answers
// "in process, then unanswered" recorded earlier_attempt_in_process.
func TestARoleSendWhoseWindowEndsAfterAForwardTheStreamMayHoldIsAnsweredMaybeStored(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	d := harness.publishDeps(t)
	unanswered := fmt.Errorf("%w: %w", bus.ErrUnacknowledged, bus.ErrForwardNotStored)
	storedNothing := fmt.Errorf("%w: %w", bus.ErrForwardNotStored, natsgo.ErrNoResponders)
	inProcess := fmt.Errorf("%w: %w: a publish under the same message id is still in process", errEarlierAttemptInProcess, bus.ErrForwardNotStored)
	for _, row := range []struct {
		name string
		// first is the first forward's error; every later forward waits for the window to end
		// and then answers later, or storedNothing where later is nil.
		first, later error
		// passing has the request report its deadline passed once the first forward ended, in
		// place of the row ending the request after the second forward.
		passing  bool
		forwards int32
		status   int
		prefix   string
		outcome  requestOutcome
		// wrapped has the answer carry the error of the last forward the stream may hold (later,
		// or first where later is nil) inside its own, as a forward that went out unacknowledged
		// is answered; otherwise the error after the prefix is that error.
		wrapped bool
	}{
		{name: "unanswered, then nothing stored", first: unanswered, forwards: 2,
			status: http.StatusServiceUnavailable, prefix: busUnansweredPrefix, outcome: outcomeBusUnavailable, wrapped: true},
		{name: "unanswered, then no time left", first: unanswered, passing: true, forwards: 1,
			status: http.StatusServiceUnavailable, prefix: busUnansweredPrefix, outcome: outcomeBusUnavailable, wrapped: true},
		{name: "in process, then nothing stored", first: inProcess, forwards: 2,
			status: http.StatusServiceUnavailable, prefix: earlierAttemptInProcessPrefix, outcome: outcomeEarlierAttemptInProcess},
		{name: "nothing stored", first: storedNothing, forwards: 2,
			status: http.StatusGatewayTimeout, outcome: outcomeDeliveryFailed},
		{name: "in process, then unanswered", first: inProcess, later: unanswered, forwards: 2,
			status: http.StatusServiceUnavailable, prefix: busUnansweredPrefix, outcome: outcomeBusUnavailable, wrapped: true},
		{name: "unanswered, then in process", first: unanswered, later: inProcess, forwards: 2,
			status: http.StatusServiceUnavailable, prefix: earlierAttemptInProcessPrefix, outcome: outcomeEarlierAttemptInProcess},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder := "ses_window_maybe_stored_" + id.New()[:8]
			role := "window-maybe-stored-" + id.New()[:8]
			claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
			passed := &atomic.Bool{}
			var made atomic.Int32
			forwarded := &testwait.Stream[int32]{}
			later, last := storedNothing, row.first
			if row.later != nil {
				later, last = row.later, row.later
			}
			d.delivery.forwardRole = func(ctx context.Context, _ string, _ contracts.Envelope, _ string, _ time.Duration, _ bus.Keep) (func() (bus.StoredAck, error), error) {
				n := made.Add(1)
				forwarded.Add(n)
				return func() (bus.StoredAck, error) {
					if n == 1 {
						passed.Store(row.passing)
						return bus.StoredAck{}, row.first
					}
					<-ctx.Done()
					return bus.StoredAck{}, later
				}, nil
			}
			request := postJSON("/v1/messages/publish", messageJSON(t, map[string]any{
				"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": "ses_window_maybe_stored_sender",
				"message": "a role message whose window ends", "idempotency_key": id.New(),
			}, nil))
			ctx, end := endableRequest(t)
			if row.passing {
				base, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				ctx = windowMaybeStoredPassing{Context: base, passed: passed}
			}
			logs := &cmdtest.LockedBuffer{}
			pending := startLimited(publishHandler(d, logging.NewWithWriter("test", logs)), logs.String, request.WithContext(ctx))
			if !row.passing {
				testwait.Next(t, "the send's second forward", forwarded, func(n int32) bool { return n == 2 })
				end()
			}
			answer := pending.answer(t)
			t.Logf("the send answered %d, Retry-After %q, after %d forwards: %s", answer.status, answer.retryAfter, made.Load(), strings.TrimSpace(answer.raw))

			answer.requireStatus(t, row.name, row.status)
			answer.requireOutcome(t, row.name, row.outcome)
			if got := made.Load(); got != row.forwards {
				t.Fatalf("%s: the send made %d forwards, want %d", row.name, got, row.forwards)
			}
			if row.status == http.StatusGatewayTimeout {
				if answer.Reason != string(sendDeliveryFailed) || answer.Holder != holder {
					t.Fatalf("%s: body %s, want reason %s naming holder %s", row.name, answer.raw, sendDeliveryFailed, holder)
				}
				return
			}
			var body listenerwire.APIError
			if err := json.Unmarshal([]byte(answer.raw), &body); err != nil {
				t.Fatalf("%s: decode %s: %v", row.name, answer.raw, err)
			}
			if answer.retryAfter != "1" || body.Code != listenerwire.CodeMaybeStored || !strings.HasPrefix(body.Error, row.prefix+": ") {
				t.Fatalf("%s: Retry-After %q, %s; want Retry-After 1, code %s and an error opening with %q",
					row.name, answer.retryAfter, answer.raw, listenerwire.CodeMaybeStored, row.prefix)
			}
			kept := strings.TrimPrefix(body.Error, row.prefix+": ")
			if row.wrapped && !strings.Contains(kept, last.Error()) {
				t.Fatalf("%s: the error after the prefix is %q, want it to carry the last uncertain forward's %q", row.name, kept, last.Error())
			}
			if !row.wrapped && kept != last.Error() {
				t.Fatalf("%s: the error after the prefix is %q, want the last uncertain forward's %q", row.name, kept, last.Error())
			}
		})
	}
}

// windowMaybeStoredPassing is a request's context that reports a deadline an hour off until passed
// is set and a moment gone once it is, and ends only with its embedded context: the moment after a
// real deadline has passed and before its timer has ended the context, at which a pass of the send
// finds no time left for a forward (forwardWindow) and answers before it forwards. The route's
// window on its held clock reports the request's deadline as its own (clocktest's deadline
// context), so the send reads this one.
type windowMaybeStoredPassing struct {
	context.Context
	passed *atomic.Bool
}

func (c windowMaybeStoredPassing) Deadline() (time.Time, bool) {
	if c.passed.Load() {
		return time.Now().Add(-time.Millisecond), true
	}
	return time.Now().Add(time.Hour), true
}
