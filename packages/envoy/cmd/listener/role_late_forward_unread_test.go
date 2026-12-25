package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARetryWhoseWithdrawalCannotBeReadIsAnsweredAnError(t *testing.T) {
	t.Parallel()
	runLateBoundsOnTheListenersClock(t)
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_unreadable_a", "ses_lateretry_unreadable_b", "lateretry-unreadable"
	const message = "a withdrawn forward whose mark cannot be read"
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	toB := withdrawn.toB
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)

	for _, fault := range []struct {
		name   string
		faults func(forced *atomic.Int32) takeoverFaultSet
	}{
		{name: "the copy is not answered", faults: func(forced *atomic.Int32) takeoverFaultSet {
			return takeoverFaultSet{lateCopyPublish: func(r string, seq uint64) error {
				if r != role || seq != withdrawn.seq {
					return nil
				}
				forced.Add(1)
				return errors.New("the stream did not answer the copy")
			}}
		}},
		{name: "the mark is not read", faults: func(forced *atomic.Int32) takeoverFaultSet {
			return takeoverFaultSet{lateMarkRead: func(r string, _ uint64) error {
				if r != role {
					return nil
				}
				forced.Add(1)
				return errors.New("the stream did not answer the read")
			}}
		}},
	} {
		var forced atomic.Int32
		setTakeoverFaults(t, rig.cfg(), fault.faults(&forced))
		before := len(linesIn(rig.harness.logs.String(), "listener publish", map[string]any{"outcome": string(outcomeLateFrameUnsettled), "status": float64(http.StatusServiceUnavailable)}))
		refused := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
		var refusal listenerwire.APIError
		if err := json.Unmarshal(refused.Body.Bytes(), &refusal); err != nil || refused.Code != http.StatusServiceUnavailable ||
			refusal.Code != listenerwire.CodeMaybeStored || refused.Header().Get("Retry-After") != "1" ||
			!strings.HasPrefix(refusal.Error, lateFrameUnsettledPrefix+": ") {
			t.Fatalf("%s: the retry answered %d %s (Retry-After %q), want 503 code %s under %q with Retry-After 1",
				fault.name, refused.Code, refused.Body.String(), refused.Header().Get("Retry-After"), listenerwire.CodeMaybeStored, lateFrameUnsettledPrefix)
		}
		if forced.Load() == 0 {
			t.Fatalf("%s: the route never reached the step the row fails: the row forces nothing", fault.name)
		}
		if after := len(linesIn(rig.harness.logs.String(), "listener publish", map[string]any{"outcome": string(outcomeLateFrameUnsettled), "status": float64(http.StatusServiceUnavailable)})); after != before+1 {
			t.Fatalf("%s: the listener wrote %d request lines recorded %s, want one more than the %d before the retry", fault.name, after, outcomeLateFrameUnsettled, before)
		}
		if got := framesOf(crashDrain(back, 2*time.Second), message); len(got) != 0 {
			t.Fatalf("%s: %s received the message %d times after a retry answered 503, want none", fault.name, a, len(got))
		}
	}

	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
	answer := requireAnswered(t, "control: the retry once the copy and the read answer", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	heardOnce(t, back, a, message, answer.EventID)
	if extra := framesOf(crashDrain(toB, time.Second), message); len(extra) != 0 {
		t.Fatalf("%s, which no longer holds the role, received the message %d times", b, len(extra))
	}
}

func runLateBoundsOnTheListenersClock(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name string
		read bool
	}{
		{name: "the copy's bound ends on the listener's clock before its send"},
		{name: "the mark read's bound ends on the listener's clock before its read", read: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listenerClock := clocktest.New(time.Now())
			rig, _ := newLateForwardRig(t, crashDeliveryClock(listenerClock))
			const a, b, role = "ses_lateretry_clock_a", "ses_lateretry_clock_b", "lateretry-clock"
			const message = "a withdrawn forward whose settling step outlives its bound"
			rig.gone(b)
			withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
			comeBack(t, rig, a, role, message, withdrawn.seq, true)
			// No handover of the role is under way when the seam moves the clock, so the move
			// ends the bound of the retry's step alone.
			rig.idle(rig.cfg(), role)
			var forced atomic.Int32
			pastTheBound := func() {
				forced.Add(1)
				listenerClock.Advance(roleForwardTimeout + time.Millisecond)
			}
			faults := takeoverFaultSet{lateCopyPublish: func(r string, seq uint64) error {
				if r == role && seq == withdrawn.seq {
					pastTheBound()
				}
				return nil
			}}
			if row.read {
				faults = takeoverFaultSet{lateMarkRead: func(r string, _ uint64) error {
					if r == role {
						pastTheBound()
					}
					return nil
				}}
			}
			setTakeoverFaults(t, rig.cfg(), faults)
			unsettled := map[string]any{"outcome": string(outcomeLateFrameUnsettled), "status": float64(http.StatusServiceUnavailable)}
			before := len(linesIn(rig.harness.logs.String(), "listener publish", unsettled))
			refused := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
			var refusal listenerwire.APIError
			if err := json.Unmarshal(refused.Body.Bytes(), &refusal); err != nil || refused.Code != http.StatusServiceUnavailable ||
				refusal.Code != listenerwire.CodeMaybeStored || refused.Header().Get("Retry-After") != "1" ||
				!strings.HasPrefix(refusal.Error, lateFrameUnsettledPrefix+": ") {
				t.Fatalf("the retry answered %d %s (Retry-After %q), want 503 code %s under %q with Retry-After 1",
					refused.Code, refused.Body.String(), refused.Header().Get("Retry-After"), listenerwire.CodeMaybeStored, lateFrameUnsettledPrefix)
			}
			if forced.Load() == 0 {
				t.Fatal("the route never reached the step whose bound the row ends: the row moves no clock")
			}
			if after := len(linesIn(rig.harness.logs.String(), "listener publish", unsettled)); after != before+1 {
				t.Fatalf("the listener wrote %d request lines recorded %s, want one more than the %d before the retry", after, outcomeLateFrameUnsettled, before)
			}
			var frames []storedEnvelope
			for _, held := range rig.stored(contracts.LegacyAgentSubject(a)) {
				if held.item.PayloadSummary == message {
					frames = append(frames, held)
				}
			}
			if len(frames) != 1 || frames[0].seq != withdrawn.seq {
				t.Fatalf("%s's subject holds %d frames of the message, want the withdrawn one alone, at %d", a, len(frames), withdrawn.seq)
			}
			if marks := withdrawalMarks(t, rig, role, ""); marks != 1 {
				t.Fatalf("role %s's kept lane holds %d withdrawal marks, want the withdrawn frame's one", role, marks)
			}
		})
	}
}

func TestARetryWhoseHolderMovesBeforeItsForwardPastAWithdrawnFrameReachesTheNewHolder(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, c, role = "ses_lateretry_moved_a", "ses_lateretry_moved_b", "ses_lateretry_moved_c", "lateretry-moved"
	const message = "a withdrawn forward whose role moves under its retry"
	withdrawn := withdrawLateForwardTo(t, rig, a, c, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)
	toB := rig.relayed(b, answerDone)

	reading, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{lateMarkRead: func(r string, _ uint64) error {
		if r == role {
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
	if got := framesOf(crashDrain(withdrawn.toB, time.Second), message); len(got) != 0 {
		t.Fatalf("%s, which had the message past the withdrawal, received it %d times more", c, len(got))
	}
	if n := copiesOf(rig.stored(contracts.LegacyAgentSubject(a)), withdrawn.eventID); n != 1 {
		t.Fatalf("%s's subject holds %d forwards of %s, want the withdrawn one alone", a, n, withdrawn.eventID)
	}
}

func TestARetryDuringItsFramesWithdrawalIsAnsweredBeforeTheMarkLands(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_window_a", "ses_lateretry_window_b", "lateretry-window"
	const message = "a retry inside its frame's withdrawal"
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	marking, mark := make(chan struct{}), make(chan struct{})
	var once, landed sync.Once
	land := func() { landed.Do(func() { close(mark) }) }
	t.Cleanup(land)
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
	rig.idle(rig.cfg(), role)
	land()
	first := testwait.Receive(t, "the first publish's answer once its mark was published", answered)
	t.Logf("the first publish answered %d %s", first.Code, first.Body.String())
	frame := firstFrameOf(t, rig, a, message)

	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	back := comeBack(t, rig, a, role, message, frame.seq, false)
	rig.idle(rig.cfg(), role)
	gotB := framesOf(crashDrain(toB, 3*time.Second), message)
	gotA := framesOf(crashDrain(back, time.Second), message)
	if (retry.Code == http.StatusOK || first.Code == http.StatusOK) && len(gotA)+len(gotB) == 0 {
		t.Fatalf("the retry answered %d and the first publish %d, and no session received the message", retry.Code, first.Code)
	}
	requireAnswered(t, "the retry inside the withdrawal", retry, a)
	requireAnswered(t, "the first publish, whose mark met the retry's copy", first, a)
	if len(gotB) != 1 || gotB[0].item.EventID != frame.item.EventID {
		t.Fatalf("%s, the role's last holder, received the message %d times, want once, under %s", b, len(gotB), frame.item.EventID)
	}
	if len(gotA) != 0 {
		t.Fatalf("%s, which no longer holds the role, received the message %d times", a, len(gotA))
	}
}

func firstFrameOf(t *testing.T, rig *crashRig, a, message string) storedEnvelope {
	t.Helper()
	for _, held := range rig.stored(contracts.LegacyAgentSubject(a)) {
		if held.item.PayloadSummary == message {
			return held
		}
	}
	t.Fatalf("the stream holds no frame of %q on %s's subject", message, a)
	return storedEnvelope{}
}
