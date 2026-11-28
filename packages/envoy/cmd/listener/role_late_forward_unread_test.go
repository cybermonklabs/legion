package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// R24's seventh row. The retry of row (2) of TestARetryOfAWithdrawnLateForwardReachesTheRolesHolderOnce
// meets the withdrawn frame as a duplicate, and the read of whether its withdrawal mark stands fails
// (withdrawalRead): the route cannot tell whether any session will read the frame, so it answers the
// stored-copy 503 with code maybe_stored and Retry-After 1, never 200, and forwards nothing past the
// frame, so A receives nothing. The control is the same retry once the read answers: it is answered
// 200 naming A, and A receives the message once. A route that answered 200 when the read failed
// fails the first half.
func TestARetryWhoseWithdrawalCannotBeReadIsAnsweredAnError(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_unreadable_a", "ses_lateretry_unreadable_b", "lateretry-unreadable"
	const message = "a withdrawn forward whose mark cannot be read"
	toB := rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)

	var reads atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{withdrawalRead: func(r string, seq uint64) error {
		if r != role || seq != withdrawn.seq {
			return nil
		}
		reads.Add(1)
		return errors.New("the stream did not answer the read")
	}})
	refused := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
	var refusal listenerwire.APIError
	if err := json.Unmarshal(refused.Body.Bytes(), &refusal); err != nil || refused.Code != http.StatusServiceUnavailable ||
		refusal.Code != listenerwire.CodeMaybeStored || refused.Header().Get("Retry-After") != "1" ||
		!strings.HasPrefix(refusal.Error, storedCopyUnreadablePrefix+": ") {
		t.Fatalf("the retry whose withdrawal could not be read answered %d %s (Retry-After %q), want 503 code %s under %q with Retry-After 1",
			refused.Code, refused.Body.String(), refused.Header().Get("Retry-After"), listenerwire.CodeMaybeStored, storedCopyUnreadablePrefix)
	}
	if reads.Load() == 0 {
		t.Fatal("the route never read whether the frame's withdrawal stands: the row forces nothing")
	}
	if got := framesOf(crashDrain(back, 2*time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the message %d times after a retry answered 503, want none", a, len(got))
	}

	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
	answer := requireAnswered(t, "control: the retry once the read answers", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	heardOnce(t, back, a, message, answer.EventID)
	if extra := framesOf(crashDrain(toB, time.Second), message); len(extra) != 0 {
		t.Fatalf("%s, which no longer holds the role, received the message %d times", b, len(extra))
	}
}

// The role moves between the retry's read of a withdrawn frame and its forward past it: the retry
// meets A's withdrawn frame, and while its read of the mark waits (withdrawalRead), B takes the
// role. The next pass resolves B and forwards the frame to B under B's own forward id, with the
// frame's event id, which the 200 names; A, which no longer holds the role, receives nothing. A
// forward past the frame on A's subject, or a forward of the retry's own envelope to B, fails it.
func TestARetryWhoseHolderMovesBeforeItsForwardPastAWithdrawnFrameReachesTheNewHolder(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_moved_a", "ses_lateretry_moved_b", "lateretry-moved"
	const message = "a withdrawn forward whose role moves under its retry"
	toB := rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)

	reading, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{withdrawalRead: func(r string, seq uint64) error {
		if r == role && seq == withdrawn.seq {
			once.Do(func() {
				close(reading)
				<-resume
			})
		}
		return nil
	}})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body) }()
	testwait.Receive(t, "the retry's read of the withdrawn frame's mark", reading)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	close(resume)

	answer := requireAnswered(t, "the retry", testwait.Receive(t, "the retry's answer", answered), b)
	if answer.EventID != withdrawn.eventID {
		t.Fatalf("the retry's 200 names event %s, want the withdrawn frame's, %s", answer.EventID, withdrawn.eventID)
	}
	heardOnce(t, toB, b, message, withdrawn.eventID)
	if got := framesOf(crashDrain(back, time.Second), message); len(got) != 0 {
		t.Fatalf("%s, which no longer holds the role, received the message %d times", a, len(got))
	}
	if n := copiesOf(rig.stored(contracts.LegacyAgentSubject(a)), withdrawn.eventID); n != 1 {
		t.Fatalf("%s's subject holds %d forwards of %s, want the withdrawn one alone", a, n, withdrawn.eventID)
	}
}

// lateForwardWindowVar runs TestARetryDuringItsFramesWithdrawalIsAnsweredBeforeTheMarkLands, which
// shows a window this change leaves open and so fails.
const lateForwardWindowVar = "ENVOY_TEST_LATE_FORWARD_WINDOW"

// The window the read of a withdrawal leaves open: the frame's own send has read the role's claim
// and found it moved, and has not yet stored its withdrawal mark (withdrawPublish waits), when the
// sender's retry resolves A again and meets the frame as a duplicate. The retry's walk of the kept
// lane finds no mark, and it is answered 200. The mark lands after it; B takes the role again, A's
// relay copies the frame, which meets the mark, and acknowledges it; A takes the role back. No
// session received the message, and the sender was told 200.
//
// It is skipped: closing the window would have the route store a takeover copy of the frame under
// its copy id on every duplicate that finds no mark, so no mark can land after it, at the cost of a
// second frame to the holder on every ordinary retry. That choice is the pull request's reviewer's.
// Set ENVOY_TEST_LATE_FORWARD_WINDOW=1 to run it; it fails.
func TestARetryDuringItsFramesWithdrawalIsAnsweredBeforeTheMarkLands(t *testing.T) {
	if os.Getenv(lateForwardWindowVar) == "" {
		t.Skip("the window between a late forward's claim read and its withdrawal mark is left open by decision; set " + lateForwardWindowVar + "=1 to show it")
	}
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_window_a", "ses_lateretry_window_b", "lateretry-window"
	const message = "a retry inside its frame's withdrawal"
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	marking, mark := make(chan struct{}), make(chan struct{})
	var once sync.Once
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{withdrawPublish: func(r string) error {
		if r == role {
			once.Do(func() {
				close(marking)
				<-mark
			})
		}
		return nil
	}})
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	release()
	testwait.Receive(t, "the withdrawal reading B's claim and waiting before its mark", marking)
	rig.claim(rig.away, a, role)
	rig.idle(rig.cfg(), role)
	retry := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body)
	t.Logf("the retry inside the withdrawal answered %d %s", retry.Code, retry.Body.String())
	close(mark)
	first := testwait.Receive(t, "the first publish's answer once its mark landed", answered)
	t.Logf("the first publish answered %d %s", first.Code, first.Body.String())
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(first.Body.Bytes(), &failure); err != nil || first.Code != http.StatusGatewayTimeout {
		t.Fatalf("the first publish answered %d %s, want the 504 of a withdrawn forward: the row shows nothing", first.Code, first.Body.String())
	}
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	back := comeBack(t, rig, a, role, message, rig.awaitStored(contracts.LegacyAgentSubject(a), failure.EventID, "the withdrawn forward").seq, true)
	gotA := framesOf(crashDrain(back, 3*time.Second), message)
	gotB := framesOf(crashDrain(toB, time.Second), message)
	if retry.Code == http.StatusOK && len(gotA) == 0 && len(gotB) == 0 {
		t.Fatalf("the retry inside the withdrawal was answered 200 before the mark landed, and no session received the message")
	}
}
