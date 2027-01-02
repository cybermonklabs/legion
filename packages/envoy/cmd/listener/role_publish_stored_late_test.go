package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestAPublishForwardStoredPastItsFenceIsAnsweredByWhatItsWithdrawalFinds: a role publish's forward to a holder that
// lost the role is stored past its fence, and the publish is answered by what the route's withdrawal of that forward
// finds. In each row the new holder gets the message once. Where the publish answered 503, the sender's retry under the
// same key finds the copy that the hand-over gave the new holder through the delivery ledger, and is answered as a
// repeat of it: the new holder holds the message once, not a second copy under the retry's event id.
func TestAPublishForwardStoredPastItsFenceIsAnsweredByWhatItsWithdrawalFinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		stall      time.Duration
		takenFirst bool
		markError  error
		readError  error
		wantStatus int
		withdrawn  bool
	}{
		{name: "withdrawn at 56 minutes", stall: 56 * time.Minute, wantStatus: http.StatusOK, withdrawn: true},
		{name: "withdrawn at 65 minutes", stall: 65 * time.Minute, wantStatus: http.StatusOK, withdrawn: true},
		{name: "taken first", stall: 56 * time.Minute, takenFirst: true, wantStatus: http.StatusOK},
		{name: "taken first, and the read of the mark not answered", stall: 56 * time.Minute, takenFirst: true, readError: errors.New("the stream did not answer the read"), wantStatus: http.StatusServiceUnavailable},
		{name: "no answer to the mark publish", stall: 56 * time.Minute, markError: errors.New("the stream did not answer the mark"), wantStatus: http.StatusServiceUnavailable},
		{name: "mark publish denied", stall: 56 * time.Minute, markError: bus.ErrPublishDenied, wantStatus: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCrashRig(t)
			const a, b, role = "ses_publate_a", "ses_publate_b", "publate"
			const message = "a publish whose forward waits past its fence"
			rig.gone(a)
			rig.claim(rig.away, a, role)
			next := rig.relayed(b, answerDone)
			body := keyedRoleMessage(t, role, crashSender, message)
			var faults takeoverFaultSet
			withdrawals := 0
			faults.beforeWithdraw = func(string, uint64) {
				withdrawals++
				if tc.takenFirst {
					rig.sweep(rig.cfg(), role)
				}
			}
			if tc.markError != nil {
				faults.withdrawPublish = func(string) error { return tc.markError }
			}
			if tc.readError != nil {
				faults.lateMarkRead = func(string, uint64) error { return tc.readError }
			}
			setTakeoverFaults(t, rig.cfg(), faults)

			held, release := rig.holdForward(message)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.serve(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
			testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
			rig.claim(rig.mux, b, role)
			rig.idle(rig.cfg(), role)
			rig.clock.advance(tc.stall)
			release()
			first := testwait.Receive(t, "the held publish's answer once its forward was released", answered)
			if withdrawals != 1 {
				t.Fatalf("the route withdrew the late forward %d times, want once: the row tests nothing", withdrawals)
			}
			if first.Code != tc.wantStatus {
				t.Fatalf("the held publish answered %d %s, want %d", first.Code, first.Body.String(), tc.wantStatus)
			}
			var eventID string
			switch {
			case tc.withdrawn:
				eventID = requireAnswered(t, "the held publish past its withdrawal", first, b).EventID
			case tc.wantStatus == http.StatusServiceUnavailable:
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
			if wantMarks := map[bool]int{true: 1, false: 0}[tc.withdrawn]; marks != wantMarks {
				t.Fatalf("the kept lane holds %d withdrawal marks of %s, want %d", marks, eventID, wantMarks)
			}
			wantEvent := eventID
			rig.sweep(rig.cfg(), role)
			rig.sweep(rig.cfg(), role)
			got := rig.throughHandover(next, b, role)
			heardUnder(t, got, message, wantEvent, "the role's holder "+b)
			received := len(framesOf(got, message))
			if received != 1 {
				t.Fatalf("the role's holder %s received the message %d times (frames %v), want exactly once", b, received, frameEvents(got))
			}
			if tc.wantStatus == http.StatusServiceUnavailable {
				retry := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body)
				if repeat := requireAnswered(t, "the sender's retry", retry, b); repeat.EventID != eventID || !repeat.Duplicate {
					t.Fatalf("the sender's retry answered %s, want a duplicate of %s, the copy that the hand-over gave %s", retry.Body.String(), eventID, b)
				}
				again := rig.throughHandover(next, b, role)
				if frames := framesOf(again, message); len(frames) != 0 {
					t.Fatalf("after the retry the role's holder %s received the message again (frames %v), want no second copy: the hand-over gave it the message under the key",
						b, frameEvents(frames))
				}
			}
		})
	}
}

func TestALateForwardWhoseHolderStillHoldsTheRoleIsNotWithdrawn(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role = "ses_publate_same_a", "ses_publate_same_b", "publate-same"
	const message = "a late forward to a holder that keeps its role"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	body := keyedRoleMessage(t, role, crashSender, message)
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
	rig.clock.advance(56 * time.Minute)
	release()
	first := testwait.Receive(t, "the held publish's answer once its forward was released", answered)
	delivered := requireAnswered(t, "the held publish", first, a)
	if marks := withdrawalMarks(t, rig, role, ""); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks of a forward whose holder still holds the role, want none", marks)
	}
	rig.claim(rig.mux, b, role)
	rig.sweep(rig.cfg(), role)
	rig.sweep(rig.cfg(), role)
	got := rig.throughHandover(next, b, role)
	heardUnder(t, got, message, delivered.EventID, b+", from the takeover's copy")
	received := len(framesOf(got, message))
	if received != 1 {
		t.Fatalf("the role's new holder %s received the message %d times, want once from the takeover's copy", b, received)
	}
}

func heardUnder(t *testing.T, got []relayedFrame, message, eventID, who string) {
	t.Helper()
	for _, frame := range framesOf(got, message) {
		if frame.item.EventID == eventID {
			return
		}
	}
	t.Fatalf("%s did not receive the message under %s before its marker (frames %v)", who, eventID, frameEvents(got))
}

func TestASenderChosenKeyCannotForgeAWithdrawalMark(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const b, role = "ses_forged_mark_b", "forged-mark"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, bus.WithdrawnCopyPrefix+uuid.NewString())
	item.PayloadSummary = "a message whose key looks like a mark's"
	if err := rig.lane.Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	if err := rig.lane.Flush(); err != nil {
		t.Fatal(err)
	}
	waitForKeptRoleMessage(t, rig.harness.client, role, item.EventID)
	next := rig.relayed(b, answerDone)
	rig.claim(rig.mux, b, role)
	rig.sweep(rig.cfg(), role)
	got := crashAwaitEvents(t, next, []string{item.EventID}, nil, "the claimant, from the kept copy")
	if len(got) == 0 {
		t.Fatal("the claimant received nothing")
	}
}
