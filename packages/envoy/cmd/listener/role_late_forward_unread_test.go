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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARetryWhoseWithdrawalCannotBeReadIsAnsweredAnError(t *testing.T) {
	t.Parallel()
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

// TestASendWhoseWithdrawalMeetsAnUnreadCopyStoresNoSecondForward holds a send's forward until the
// stream stores it past its fence and the role has moved, with the withdrawal's id already held by a
// takeover's copy that the new holder has read, or by an earlier withdrawal. While that id cannot be
// read, the send answers 503 maybe_stored and stores nothing more. Once it can, the same send
// stores no second forward past the copy, and one past the withdrawal.
func TestASendWhoseWithdrawalMeetsAnUnreadCopyStoresNoSecondForward(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tag string
		forwards  int
		hold      func(t *testing.T, rig *crashRig, role, a string, seq uint64)
	}{
		{"a takeover's copy", "copied", 1, func(_ *testing.T, rig *crashRig, role, _ string, _ uint64) {
			rig.sweep(rig.cfg(), role)
		}},
		{"an earlier withdrawal", "marked", 2, func(t *testing.T, rig *crashRig, role, a string, seq uint64) {
			for _, frame := range rig.stored(contracts.LegacyAgentSubject(a)) {
				if frame.seq != seq {
					continue
				}
				if withdrawn, err := withdrawLateForward(rig.ctx, rig.cfg(), role, a, frame.item, seq, bus.Keep{}); err != nil || !withdrawn {
					t.Errorf("the earlier withdrawal = %t, %v; want its mark stored", withdrawn, err)
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newLateForwardRig(t)
			a, b, role := "ses_unread_"+row.tag+"_a", "ses_unread_"+row.tag+"_b", "unread-"+row.tag
			const message = "a late forward whose withdrawal's id cannot be read"
			toB := rig.relayed(b, answerDone)
			rig.gone(a)
			rig.claim(rig.away, a, role)
			body := keyedRoleMessage(t, role, crashSender, message)
			var holding atomic.Bool
			var unread atomic.Int32
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
				beforeWithdraw: func(r string, seq uint64) {
					if r == role && holding.CompareAndSwap(false, true) {
						row.hold(t, rig, role, a, seq)
					}
				},
				lateMarkRead: func(r string, _ uint64) error {
					if r != role {
						return nil
					}
					unread.Add(1)
					return errors.New("the stream did not answer the read")
				},
			})
			held, release := rig.holdForward(message)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.send(rig.mux, http.MethodPost, publishRoute, body) }()
			testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
			rig.claim(rig.mux, b, role)
			rig.idle(rig.cfg(), role)
			rig.clock.advance(56 * time.Minute)
			release()
			refused := testwait.Receive(t, "the held publish's answer once its forward was released", answered)
			var refusal listenerwire.APIError
			if err := json.Unmarshal(refused.Body.Bytes(), &refusal); err != nil || refused.Code != http.StatusServiceUnavailable ||
				refusal.Code != listenerwire.CodeMaybeStored || refused.Header().Get("Retry-After") != "1" {
				t.Fatalf("the send answered %d %s (Retry-After %q), want 503 %s with Retry-After 1", refused.Code, refused.Body.String(), refused.Header().Get("Retry-After"), listenerwire.CodeMaybeStored)
			}
			if unread.Load() == 0 {
				t.Fatal("the send never read what holds its withdrawal's id: the row forces nothing")
			}
			agent := contracts.LegacyAgentSubject(a)
			first := rig.stored(agent)
			if len(first) != 1 || len(rig.stored(contracts.LegacyAgentSubject(b))) != row.forwards%2 {
				t.Fatalf("after the 503 %s holds %d forwards and %s %d, want the late one alone, and the takeover's copy where there is one", a, len(first), b, len(rig.stored(contracts.LegacyAgentSubject(b))))
			}
			if row.forwards == 1 {
				heardOnce(t, toB, b+", from the takeover's copy", message, first[0].item.EventID)
			}

			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
			comeBack(t, rig, a, role, message, first[0].seq, true)
			again := requireAnswered(t, "the send again, once the read answers", rig.send(rig.mux, http.MethodPost, publishRoute, body), a)
			if got := copiesOf(rig.stored(agent), first[0].item.EventID); again.EventID != first[0].item.EventID || got != row.forwards {
				t.Errorf("the send again names event %s, and %s holds %d forwards of %s; want that event and %d", again.EventID, a, got, first[0].item.EventID, row.forwards)
			}
		})
	}
}
