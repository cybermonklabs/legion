package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A publish-route forward that the stream stores later than the fence and the route's own budget
// after the resolution that chose its holder (roles.ForwardStoredTooLate) is answered by what its
// withdrawal finds (withdrawLateForward): 504 when its withdrawal mark landed first, 200 when a
// takeover's copy landed first, and 503 maybe_stored when no mark can be published at all. In each
// row the route resolves A, passes the fence, and its forward waits inside the listener's forward
// (holdForward) while B takes the role, the claim's own pass and handover end (crashRig.idle) and
// the listener's clock moves on; released, the stream stores the forward on A's own subject,
// where it stays. The claim's pass has ended before the release, so in no row does it copy the
// forward: on a loaded machine it ran late, copied the forward first, and a "withdrawn" row read
// the "taken first" answer.
//
//   - "withdrawn", at 56 and at 65 minutes: the mark stores first, the send is answered 504
//     naming A and roles.ErrForwardStoredTooLate, and the mark stays on the kept lane. The
//     sender's retry reaches B, and B receives the message exactly once through two sweeps after
//     it. At 56 minutes B's takeover record still copies from A's subject, so a copy of the forward
//     beside the retry would give B the message twice under two event ids: the head before the
//     withdrawal did.
//   - "taken first": a sweep copies the forward to the kept lane and hands it to B before the
//     withdrawal, which finds the copy there, so the send is answered 200, and B has it once.
//   - "no answer to the mark publish" and "mark publish denied": the listener cannot withdraw
//     the frame. It returns 503 maybe_stored with Retry-After. No withdrawal mark is stored.
//     The sender's retry, which that answer invites, then reaches B a second time under a new
//     event id: the duplicate this branch accepts in place of a loss nothing reports.
//
// What B received is read up to a marker on its own subject once no handover runs
// (crashRig.throughHandover), with no quiet window.
func TestAPublishForwardStoredPastItsFenceIsAnsweredByWhatItsWithdrawalFinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		stall      time.Duration
		takenFirst bool
		markError  error
		wantStatus int
	}{
		{name: "withdrawn at 56 minutes", stall: 56 * time.Minute, wantStatus: http.StatusGatewayTimeout},
		{name: "withdrawn at 65 minutes", stall: 65 * time.Minute, wantStatus: http.StatusGatewayTimeout},
		{name: "taken first", stall: 56 * time.Minute, takenFirst: true, wantStatus: http.StatusOK},
		{name: "no answer to the mark publish", stall: 56 * time.Minute, markError: errors.New("the stream did not answer the mark"), wantStatus: http.StatusServiceUnavailable},
		{name: "mark publish denied", stall: 56 * time.Minute, markError: bus.ErrPublishDenied, wantStatus: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCrashRig(t)
			const a, b, role = "ses_publate_a", "ses_publate_b", "publate"
			const message = "a publish whose forward waits past its fence"
			rig.gone(t, a)
			rig.claim(t, rig.away, a, role)
			next := rig.relayed(t, b, answerDone)
			body := keyedRoleMessage(t, role, crashSender, message)
			var faults takeoverFaultSet
			withdrawals := 0
			// The hook runs on the send's goroutine, so it takes no T: in the "taken first" row it
			// waits at the seam while the row waits for no handover to run (crashRig.idle), and
			// then sweeps once.
			atWithdraw, proceed := make(chan struct{}), make(chan struct{})
			var withdrawOnce, proceedOnce sync.Once
			allowSweep := func() { proceedOnce.Do(func() { close(proceed) }) }
			faults.beforeWithdraw = func(string, uint64) {
				withdrawals++
				if tc.takenFirst {
					withdrawOnce.Do(func() {
						close(atWithdraw)
						<-proceed
						sweepOnce(rig.ctx, rig.cfg())
					})
				}
			}
			if tc.markError != nil {
				faults.withdrawPublish = func(string) error { return tc.markError }
			}
			setTakeoverFaults(t, rig.cfg(), faults)

			held, release := rig.holdForward(message)
			answered := make(chan *httptest.ResponseRecorder, 1)
			done := make(chan struct{})
			t.Cleanup(func() {
				allowSweep()
				release()
				testwait.Receive(t, "the held publish to finish", done)
			})
			go func() {
				defer close(done)
				answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body)
			}()
			testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
			rig.claim(t, rig.mux, b, role)
			// B's claim starts a handover in a goroutine of its own (runTakenRoleDrain), whose pass
			// copies A's subject to the kept lane. The row waits for it to end while the forward is
			// still held: a pass that ran after the release could copy the forward before its
			// withdrawal mark, and a "withdrawn" row would be answered 200, as "taken first" is.
			rig.idle(t, rig.cfg(), role)
			rig.clock.advance(tc.stall)
			release()
			if tc.takenFirst {
				testwait.Receive(t, "the held publish to reach its withdrawal seam", atWithdraw)
				rig.idle(t, rig.cfg(), role)
				allowSweep()
			}
			first := testwait.Receive(t, "the held publish's answer once its forward was released", answered)
			if withdrawals != 1 {
				t.Fatalf("the route withdrew the late forward %d times, want once: the row tests nothing", withdrawals)
			}
			if first.Code != tc.wantStatus {
				t.Fatalf("the held publish answered %d %s, want %d", first.Code, first.Body.String(), tc.wantStatus)
			}
			// The forward the answer judges stays on A's own subject in every row.
			var eventID string
			switch tc.wantStatus {
			case http.StatusGatewayTimeout:
				var failure listenerwire.RoleSendFailure
				if err := json.Unmarshal(first.Body.Bytes(), &failure); err != nil || failure.Reason != string(sendDeliveryFailed) ||
					failure.Holder != a || !strings.Contains(failure.Error, roles.ErrForwardStoredTooLate.Error()) {
					t.Fatalf("the held publish answered %s, want delivery_failed naming %s and %q", first.Body.String(), a, roles.ErrForwardStoredTooLate)
				}
				eventID = failure.EventID
			case http.StatusServiceUnavailable:
				var refusal listenerwire.APIError
				if err := json.Unmarshal(first.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeMaybeStored ||
					first.Header().Get("Retry-After") != "1" || !strings.Contains(refusal.Error, roles.ErrForwardStoredTooLate.Error()) {
					t.Fatalf("the held publish answered %s (Retry-After %q), want code %s naming %q with Retry-After 1",
						first.Body.String(), first.Header().Get("Retry-After"), listenerwire.CodeMaybeStored, roles.ErrForwardStoredTooLate)
				}
				for _, held := range rig.stored(contracts.LegacyAgentSubject(a)) {
					if held.item.PayloadSummary == message {
						eventID = held.item.EventID
					}
				}
			default:
				var delivered listenerwire.PublishResponse
				if err := json.Unmarshal(first.Body.Bytes(), &delivered); err != nil {
					t.Fatalf("decode the held publish's answer %s: %v", first.Body.String(), err)
				}
				eventID = delivered.EventID
			}
			rig.awaitStored(contracts.LegacyAgentSubject(a), eventID, "the late forward on "+a+"'s own subject")
			marks := withdrawalMarks(t, rig, role, eventID)
			if wantMarks := map[bool]int{true: 1, false: 0}[tc.wantStatus == http.StatusGatewayTimeout]; marks != wantMarks {
				t.Fatalf("the kept lane holds %d withdrawal marks of %s, want %d", marks, eventID, wantMarks)
			}
			retryEventID := func(retry *httptest.ResponseRecorder) string {
				delivered := requireAnswered(t, "the sender's retry", retry, b)
				if delivered.EventID == "" || delivered.EventID == eventID {
					t.Fatalf("the sender's retry answered with event id %q, want a new id distinct from %q", delivered.EventID, eventID)
				}
				return delivered.EventID
			}
			wantEvent := eventID
			if tc.wantStatus == http.StatusGatewayTimeout {
				retry := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body)
				wantEvent = retryEventID(retry)
			}
			rig.sweep(t, rig.cfg(), role)
			rig.sweep(t, rig.cfg(), role)
			got := rig.throughHandover(t, next, b, role)
			heardUnder(t, got, message, wantEvent, "the role's holder "+b)
			received := len(framesOf(got, message))
			if received != 1 {
				t.Fatalf("the role's holder %s received the message %d times (frames %v), want exactly once", b, received, frameEvents(got))
			}
			if tc.wantStatus == http.StatusServiceUnavailable {
				retry := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body)
				retryEvent := retryEventID(retry)
				again := rig.throughHandover(t, next, b, role)
				heardUnder(t, again, message, retryEvent, "the role's holder "+b+", from the retry")
				events := map[string]bool{}
				for _, frame := range framesOf(append(got, again...), message) {
					events[frame.item.EventID] = true
				}
				if len(events) != 2 {
					t.Fatalf("after the retry the role's holder received the message under %d event ids, want 2: the accepted duplicate of the 503 branch", len(events))
				}
			}
		})
	}
}

// A late-stored forward whose holder still holds the role is not withdrawn: the holder reads it
// from its own subject, and a takeover copies it should the holder lose the role. So the send is
// answered 200, no mark is on the lane, and when B takes the role from the gone holder A, the
// sweep's copy of the forward reaches B once, read up to a marker on B's own subject once no
// handover runs (crashRig.throughHandover). The head before this rule withdrew it, answered 504,
// and the mark then stopped the takeover's copy, so B never received the message and A never read
// it.
func TestALateForwardWhoseHolderStillHoldsTheRoleIsNotWithdrawn(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role = "ses_publate_same_a", "ses_publate_same_b", "publate-same"
	const message = "a late forward to a holder that keeps its role"
	rig.gone(t, a)
	rig.claim(t, rig.away, a, role)
	next := rig.relayed(t, b, answerDone)
	body := keyedRoleMessage(t, role, crashSender, message)
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
	rig.clock.advance(56 * time.Minute)
	release()
	first := testwait.Receive(t, "the held publish's answer once its forward was released", answered)
	delivered := requireAnswered(t, "the held publish", first, a)
	if marks := withdrawalMarks(t, rig, role, ""); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks of a forward whose holder still holds the role, want none", marks)
	}
	rig.claim(t, rig.mux, b, role)
	rig.sweep(t, rig.cfg(), role)
	rig.sweep(t, rig.cfg(), role)
	got := rig.throughHandover(t, next, b, role)
	heardUnder(t, got, message, delivered.EventID, b+", from the takeover's copy")
	received := len(framesOf(got, message))
	if received != 1 {
		t.Fatalf("the role's new holder %s received the message %d times, want once from the takeover's copy", b, received)
	}
}

// heardUnder fails t unless got, the frames who received before its marker (crashRig.throughHandover),
// holds message under eventID.
func heardUnder(t *testing.T, got []relayedFrame, message, eventID, who string) {
	t.Helper()
	for _, frame := range framesOf(got, message) {
		if frame.item.EventID == eventID {
			return
		}
	}
	t.Fatalf("%s did not receive the message under %s before its marker (frames %v)", who, eventID, frameEvents(got))
}

// A sender's own message whose dedupe key begins as a withdrawal mark's does is no mark: the mark
// is told by the message id only the listener sets (isWithdrawnFrame). A role message published
// on the lane, to a role nobody holds, under the key `withdrawn.<id>` is kept, and handed to the
// session that then claims the role, once. The head that told a mark by the key's prefix alone
// ended that copy as a mark, so the session never received it.
func TestASenderChosenKeyCannotForgeAWithdrawalMark(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const b, role = "ses_forged_mark_b", "forged-mark"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, withdrawnFrameKeyPrefix+uuid.NewString())
	item.PayloadSummary = "a message whose key looks like a mark's"
	if err := rig.lane.Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	if err := rig.lane.Flush(); err != nil {
		t.Fatal(err)
	}
	waitForKeptRoleMessage(t, rig.harness.client, role, item.EventID)
	next := rig.relayed(t, b, answerDone)
	rig.claim(t, rig.mux, b, role)
	rig.sweep(t, rig.cfg(), role)
	got := crashAwaitEvents(t, next, []string{item.EventID}, nil, "the claimant, from the kept copy")
	if len(got) == 0 {
		t.Fatal("the claimant received nothing")
	}
}
