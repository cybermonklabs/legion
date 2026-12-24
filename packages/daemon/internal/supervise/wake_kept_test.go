package supervise

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func waitingPlace(t *testing.T, m *Machine) *wakepace.Place {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.wake == nil || m.wake.place == nil {
		t.Fatal("the machine holds no paced place")
	}
	return m.wake.place
}

func TestAStoppedLaunchKeepsItsPositionForTheNextLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		charged  bool
		ownFirst bool
	}{
		{name: "controller stop and phase retry"},
		{name: "charged death retains First", charged: true},
		{name: "own First wins over kept Second", ownFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			pacer := h.deps.WakePace.Pacer
			starts := 0
			if tc.charged {
				h.reach(StateReady)
				starts = 1
			}
			pacer.Join(wakepace.Second)
			if tc.charged {
				h.observe(runtime.Gone)
			} else {
				h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			}
			original := waitingPlace(t, h.m)
			if tc.charged && (original.Queue() != wakepace.First || !h.claim().DeathCharged) {
				t.Fatalf("the charged death's relaunch waits in %s, charged %t; want the first queue before the stop",
					original.Queue(), h.claim().DeathCharged)
			}
			joined := original.JoinedAt()
			h.must(RequestStop{Claim: h.token, By: AskedByController})
			h.wantState(StateQueued)
			if !original.Estimate().IsZero() {
				t.Fatal("a stopped launch still occupies the pacing queue")
			}
			if tc.charged && h.claim().DeathCharged {
				t.Fatal("the stop did not clear the charged death")
			}
			h.clock.Advance(2 * (wakeInterval + wakePart))
			pacer.Join(wakepace.Second)
			queue := wakepace.Second
			if tc.charged || tc.ownFirst {
				queue = wakepace.First
			}
			younger := pacer.Join(queue)
			if tc.ownFirst {
				h.markMessage(h.m, h.clock.Now())
			}
			h.must(RequestRetry{Claim: h.token, From: AskedLaunch()})
			returned := waitingPlace(t, h.m)
			if returned.Queue() != queue || !returned.Before(younger) || !returned.JoinedAt().Equal(joined) {
				t.Fatalf("the returned place waits in %s, joined %s, until %s, the younger place until %s; want the old join %s and an earlier turn in %s",
					returned.Queue(), returned.JoinedAt(), returned.Estimate(), younger.Estimate(), joined, queue)
			}
			h.advanceToTurn(h.m)
			h.wantStarts(h.token, starts+1)
			h.wantWakeLine(h.token, "keptPlace=true", "queue="+queue.String())
			let, out := returned.Let()
			if !out || !let.KeptPlace || !let.JoinedAt.Equal(joined) {
				t.Fatalf("the returned launch's let-out = %+v, out %t; want it kept, joined at %s", let, out, joined)
			}
			h.m.mu.Lock()
			kept := h.m.keptPlace
			h.m.mu.Unlock()
			if !kept.IsZero() {
				t.Fatal("the machine kept the position after its next let-out")
			}
		})
	}
}

func TestASignOffPromotesAKeptSecondPlaceWithoutLosingItsPosition(t *testing.T) {
	t.Parallel()
	h := pacedHarnessOf(t, mergerClaim(mergerToken, StateQueued))
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Second)
	h.startedBy(h.m, 40)
	h.must(RequestSpawn{Claim: h.token, From: WorkflowLaunch(40)})
	original := waitingPlace(t, h.m)
	if original.Queue() != wakepace.Second {
		t.Fatalf("the unsigned launch waits in %s, want the second queue", original.Queue())
	}
	joined := original.JoinedAt()
	h.must(RequestStop{Claim: h.token, By: AskedByController})
	h.wantState(StateQueued)
	if !original.Estimate().IsZero() {
		t.Fatal("the stopped launch still occupies the pacing queue")
	}
	h.clock.Advance(2 * (wakeInterval + wakePart))
	pacer.Join(wakepace.Second)
	younger := h.machineFor(endedClaim(secondToken))
	h.markMessage(younger, h.clock.Now())
	h.mustPostTo(younger, RequestSpawn{Claim: secondToken, From: AutomaticLaunch()})
	other := h.machineFor(wakeClaim(thirdToken, StateQueued))
	h.mustPostTo(other, RequestSpawn{Claim: thirdToken, From: AutomaticLaunch()})

	h.signOffStart(h.m, 41)
	if c := h.claim(); !c.SignOffMarked() {
		t.Fatal("the stopped merger has no standing sign-off mark")
	}
	h.must(RequestRetry{Claim: h.token, From: WorkflowLaunch(41)})
	returned := waitingPlace(t, h.m)
	if returned.Queue() != wakepace.First || !returned.Before(waitingPlace(t, younger)) || !returned.JoinedAt().Equal(joined) {
		t.Fatalf("the returned place waits in %s, joined %s, until %s; want the old join %s in the first queue before the younger wake",
			returned.Queue(), returned.JoinedAt(), returned.Estimate(), joined)
	}
	h.wantStarts(h.token, 0)
	h.wantStarts(secondToken, 0)
	h.wantStarts(thirdToken, 0)

	h.advanceToTurn(h.m)

	h.wantStarts(h.token, 1)
	h.wantStarts(secondToken, 0)
	h.wantStarts(thirdToken, 0)
	let, out := returned.Let()
	if !out || !let.KeptPlace || !let.JoinedAt.Equal(joined) || let.Turns != 2 {
		t.Fatalf("the returned launch's let-out = %+v, out %t; want the kept join %s and two turns", let, out, joined)
	}
	h.wantWakeLine(h.token, "paced=true", "keptPlace=true", "queue=message", "reason=sign-off", "turnsWaited=2",
		"waitedFor="+let.At.Sub(joined).String(),
		"joinedAt="+joined.Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00"),
		"letOutAt="+let.At.Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00"))
	h.advanceToTurn(younger)
	h.wantStarts(secondToken, 1)
	h.wantStarts(thirdToken, 0)
	h.wantWakeLine(secondToken, "queue=message", "reason=message")
	h.advanceToTurn(other)
	h.wantStarts(thirdToken, 1)
	wantNoReason(t, h.wantWakeLine(thirdToken, "queue=other"))
}

func TestAnOperatorsRetryOfAStoppedKeptLaunchIsStillImmediate(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Second)
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	h.must(RequestStop{Claim: h.token, By: AskedByOperator})
	younger := pacer.Join(wakepace.Second)
	h.must(RequestAskedRetry{Claim: h.token, By: AskedByOperator})
	h.wantStarts(h.token, 1)
	if h.m.View().WakeWaiting != nil {
		t.Fatal("the operator's retry waited for the kept place")
	}
	if _, out := younger.Let(); out {
		t.Fatal("the operator's unpaced retry spent a paced turn")
	}
	h.wantWakeLine(h.token, "paced=false", "keptPlace=true")
}

func TestALetOutKeptPlaceCannotBeKeptAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		end, next Event
	}{
		{"a stop", RequestStop{Claim: testToken, By: AskedByController}, RequestRetry{Claim: testToken, From: AskedLaunch()}},
		{"the daemon's end", RequestEnd{Claim: testToken, Reason: "end after the let-out"},
			RequestSpawn{Claim: testToken, From: AutomaticLaunch()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			pacer := h.deps.WakePace.Pacer
			pacer.Join(wakepace.Second)
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			h.must(RequestStop{Claim: h.token, By: AskedByController})
			h.must(RequestRetry{Claim: h.token, From: AskedLaunch()})
			returned := waitingPlace(t, h.m)
			returned.Bind(nil)
			h.clock.Advance(wakeInterval + wakePart)
			if _, out := returned.Let(); !out {
				t.Fatal("the returned place did not have its turn")
			}
			h.must(tc.end)
			younger := pacer.Join(wakepace.Second)
			h.must(tc.next)
			fresh := waitingPlace(t, h.m)
			if !younger.Before(fresh) {
				t.Fatalf("a place let out before %s was kept and used twice", tc.name)
			}
		})
	}
}

func TestAKeptPlaceReturnedToAnIdlePacerKeepsItsOldJoinTime(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Second)
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	joined := waitingPlace(t, h.m).JoinedAt()
	h.must(RequestStop{Claim: h.token, By: AskedByController})
	h.clock.Advance(2 * (wakeInterval + wakePart))
	waited := h.clock.Now().Sub(joined)
	h.must(RequestRetry{Claim: h.token, From: AskedLaunch()})
	h.wantStarts(h.token, 1)
	h.wantWakeLine(h.token, "paced=true", "keptPlace=true", "waited=true", "waitedFor="+waited.String(), "turnsWaited=1")
}

func TestTheDaemonsEndOfAReturnedLaunchLeavesItsKeptPositionToTheNextLaunch(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Second)
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	h.must(RequestStop{Claim: h.token, By: AskedByController})
	h.must(RequestRetry{Claim: h.token, From: AskedLaunch()})
	returned := waitingPlace(t, h.m)

	h.must(RequestEnd{Claim: h.token, Reason: "the issue closed"})

	h.wantState(StateQueued)
	h.m.mu.Lock()
	kept := h.m.keptPlace
	h.m.mu.Unlock()
	if kept.IsZero() || !returned.Estimate().IsZero() {
		t.Fatalf("after the daemon's end the machine keeps %+v and the returned place estimates %s; want the position kept and the place given up",
			kept, returned.Estimate())
	}

	later := pacer.Join(wakepace.Second)
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	next := waitingPlace(t, h.m)
	if !next.JoinedAt().Equal(returned.JoinedAt()) || !next.Before(later) {
		t.Fatalf("the next launch joined %s and waits until %s, the later place until %s; want the kept join %s, ahead of the later place",
			next.JoinedAt(), next.Estimate(), later.Estimate(), returned.JoinedAt())
	}
	h.advanceToTurn(h.m)
	h.wantStarts(h.token, 1)
	if _, out := later.Let(); out {
		t.Fatal("the place that joined after the daemon's end was let out with the claim's launch")
	}
	h.wantWakeLine(h.token, "paced=true", "keptPlace=true")
}

func TestAFreshSessionKeepsTheWaitingLaunchsPosition(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fresh bool
	}{
		{name: "a fresh session", fresh: true},
		{name: "the daemon's end, then a start", fresh: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			pacer := h.deps.WakePace.Pacer
			pacer.Join(wakepace.Second)
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			waiting := waitingPlace(t, h.m)
			later := pacer.Join(wakepace.Second)

			if tc.fresh {
				h.must(RequestFreshSession{Claim: h.token, By: AskedByController})
			} else {
				h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"})
				h.wantState(StateQueued)
				h.m.mu.Lock()
				kept := h.m.keptPlace
				h.m.mu.Unlock()
				if !kept.IsZero() || !waiting.Estimate().IsZero() {
					t.Fatalf("after the daemon's end the machine keeps %+v and the waiting place estimates %s; want no position kept and the place given up",
						kept, waiting.Estimate())
				}
				h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			}

			next := waitingPlace(t, h.m)
			if next.Before(later) != tc.fresh {
				t.Fatalf("the next launch waits until %s and the later place until %s; want the launch ahead of the later place %t",
					next.Estimate(), later.Estimate(), tc.fresh)
			}
			if !tc.fresh {
				return
			}
			if !next.JoinedAt().Equal(waiting.JoinedAt()) {
				t.Fatalf("the fresh session's launch joined %s, want the kept join %s", next.JoinedAt(), waiting.JoinedAt())
			}
			h.advanceToTurn(h.m)
			h.wantStarts(h.token, 1)
			if _, out := later.Let(); out {
				t.Fatal("the place that joined before the fresh session was let out with the claim's launch")
			}
			h.wantWakeLine(h.token, "paced=true", "keptPlace=true")
		})
	}
}

func TestAnOperatorsRetryOfAReturnedWaitingLaunchNamesItsKeptPlace(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Second)
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	h.must(RequestStop{Claim: h.token, By: AskedByController})
	h.must(RequestRetry{Claim: h.token, From: AskedLaunch()})
	waitingPlace(t, h.m)
	younger := pacer.Join(wakepace.Second)

	h.must(RequestAskedRetry{Claim: h.token, By: AskedByOperator})

	h.wantStarts(h.token, 1)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the operator's retry left wake %+v waiting", *held)
	}
	if _, out := younger.Let(); out {
		t.Fatal("the operator's unpaced retry spent a paced turn")
	}
	h.wantWakeLine(h.token, "paced=false", "keptPlace=true")
	h.m.mu.Lock()
	kept := h.m.keptPlace
	h.m.mu.Unlock()
	if !kept.IsZero() {
		t.Fatal("the machine kept the position after the retry ran the launch")
	}
}

func TestAPacerLetOutNamesItsFirstJoinThroughAMark(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Second)
	pacer.Join(wakepace.Second)
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	place := waitingPlace(t, h.m)
	joined := place.JoinedAt()

	h.clock.Advance(wakeInterval + wakePart)
	if _, out := place.Let(); out || place.Queue() != wakepace.Second {
		t.Fatal("the launch did not wait out the turn ahead of it in the second queue")
	}
	h.markMessage(h.m, h.clock.Now())
	if place.Queue() != wakepace.First {
		t.Fatal("the mark did not move the launch to the first queue")
	}

	h.advanceToTurn(h.m)

	let, out := place.Let()
	if !out || let.KeptPlace || !let.JoinedAt.Equal(joined) || let.Turns != 2 {
		t.Fatalf("the launch's turn = %+v, out %t; want its first join %s and two turns, no kept place", let, out, joined)
	}
	line := h.wantWakeLine(h.token, "queue=message", "turnsWaited=2",
		"joinedAt="+joined.Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00"))
	if strings.Contains(line, "keptPlace") {
		t.Fatalf("a launch that took no kept position names one: %s", line)
	}
}

func releasedKeptPlace(t *testing.T, h *harness, restore func()) time.Time {
	t.Helper()
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Second)
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	joined := waitingPlace(t, h.m).JoinedAt()
	restore()
	returned := waitingPlace(t, h.m)
	if !returned.JoinedAt().Equal(joined) {
		t.Fatalf("the restored launch waits at a place joined %s, want the kept position's join %s", returned.JoinedAt(), joined)
	}
	returned.Bind(nil)
	h.clock.Advance(wakeInterval + wakePart)
	if let, out := returned.Let(); !out || !let.KeptPlace || !let.JoinedAt.Equal(joined) {
		t.Fatalf("the restored place's let-out = %+v, out %t; want the kept position let out before the event", let, out)
	}
	h.m.mu.Lock()
	unhandled := h.m.wake != nil && h.m.wake.place == returned
	kept := h.m.keptPlace != (wakepace.KeptPlace{})
	h.m.mu.Unlock()
	if !unhandled || !kept {
		t.Fatalf("after the let-out the machine holds the released wake %t and a kept position %t; want both, the let-out unhandled", unhandled, kept)
	}
	h.wantStarts(h.token, 0)
	return joined
}

func wantFreshPlaceBehind(t *testing.T, h *harness, younger *wakepace.Place, joined time.Time, what string, keptAfter bool) {
	t.Helper()
	fresh := waitingPlace(t, h.m)
	before, freshJoined := fresh.Before(younger), fresh.JoinedAt()
	h.advanceToTurn(h.m)
	let, out := fresh.Let()
	_, youngerOut := younger.Let()
	if before || freshJoined.Equal(joined) || !out || let.KeptPlace || !youngerOut {
		t.Fatalf("after %s the next launch waited at a place joined %s (the spent position's original join %s), ahead of the younger place %t; its let-out = %+v (out %t), and the younger place was let out first %t; the machine still kept a position when the launch was raised %t; want a fresh join behind the younger place",
			what, freshJoined, joined, before, let, out, youngerOut, keptAfter)
	}
	h.wantStarts(h.token, 1)
}

func TestAReleasedKeptPositionIsNotReusedWhenAPauseOpens(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restore func(h *harness)
		ask     Event
	}{
		{
			name: "the operator's start of a phase-retried launch",
			restore: func(h *harness) {
				h.must(RequestStop{Claim: h.token, By: AskedByController})
				h.must(RequestRetry{Claim: h.token, From: AskedLaunch()})
			},
			ask: RequestSpawn{Claim: testToken, From: AskedLaunch(), Exempt: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
			pacer := h.deps.WakePace.Pacer
			joined := releasedKeptPlace(t, h, func() { tc.restore(h) })

			flag.set(7)
			h.must(tc.ask)

			h.wantStarts(h.token, 0)
			const heldLine = "supervise: the project is paused; its gate holds this claim's launch, and the claim's session is ended for the pause"
			if lines := h.logs.lines(heldLine, "claim="+string(h.token), "pause=7"); len(lines) != 1 {
				t.Fatalf("held lines = %v, want the pause's gate to have held the request's launch once", lines)
			}
			h.m.mu.Lock()
			held := h.m.wake
			placeless := held != nil && held.pause == 7 && held.place == nil
			h.m.mu.Unlock()
			if !placeless || !h.armed(TimerPause) {
				t.Fatalf("after the request the machine holds wake %+v, its stop posted %t; want a launch the pause's gate holds with no place",
					held, h.armed(TimerPause))
			}

			h.advance(0)
			h.wantSessionEnded("")
			h.m.mu.Lock()
			keptAfter := !h.m.keptPlace.IsZero()
			h.m.mu.Unlock()

			younger := pacer.Join(wakepace.Second)
			if _, out := younger.Let(); out {
				t.Fatal("the younger place was let out at its join; it must wait for the comparison")
			}
			flag.set(0)
			h.must(ResumePause{Claim: h.token, Pause: 7})
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})

			wantFreshPlaceBehind(t, h, younger, joined, "the pause's end and resume", keptAfter)
		})
	}
}

func TestAReleasedKeptPositionIsNotReusedAfterARefusedWrite(t *testing.T) {
	t.Parallel()
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.pace = pacedDeps(wakeRate)
		h.pace(&h.deps)
	})
	pacer := h.deps.WakePace.Pacer
	joined := releasedKeptPlace(t, h, func() {
		h.must(RequestStop{Claim: h.token, By: AskedByController})
		h.must(RequestRetry{Claim: h.token, From: AskedLaunch()})
	})

	mark := s.mark()
	s.refuseCalls("PutClaimAndDelivery")
	if err := h.handle(RequestDeliver{Claim: h.token, ID: "row-7", Task: "implement the plan", Row: 7}); !errors.Is(err, s.err) {
		t.Fatalf("the task's delivery returned %v, want the store's refusal", err)
	}
	s.refuseWhere(nil)
	s.wantOneRefusalLast(t, mark, "PutClaimAndDelivery")
	if lines := h.logs.lines(RereadLine, "claim="+string(h.token)); len(lines) != 1 {
		t.Fatalf("reread lines = %v, want the one rebuild after the refusal", lines)
	}
	h.m.mu.Lock()
	rebuiltWake, relaunch := h.m.wake, h.m.relaunch
	keptAfter := !h.m.keptPlace.IsZero()
	h.m.mu.Unlock()
	if rebuiltWake != nil || relaunch == nil || !h.armed(TimerRelaunch) {
		t.Fatalf("after the rebuild the machine holds wake %+v and relaunch %+v, its timer armed %t; want no wake and the unfinished launch paced again",
			rebuiltWake, relaunch, h.armed(TimerRelaunch))
	}
	h.wantState(StateLaunching)
	h.wantStarts(h.token, 0)

	h.advance(testProbe - wakePart)
	pacer.Join(wakepace.Second)
	younger := pacer.Join(wakepace.Second)
	if _, out := younger.Let(); out {
		t.Fatal("the younger place was let out at its join; it must wait for the comparison")
	}
	h.advance(wakePart)

	wantFreshPlaceBehind(t, h, younger, joined, "the refused write's rebuild", keptAfter)
}

func TestARestartedLaunchPrefersItsSavedPlaceToTheBootsCarriedPlace(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	old := h.deps.WakePace.Pacer
	old.SetBoot(1)
	old.Join(wakepace.Second)
	kept, waiting := old.Join(wakepace.Second).Keep()
	if !waiting {
		t.Fatal("the original position was not waiting")
	}
	saved := kept.Save()
	if saved == nil {
		t.Fatal("the original position was not saved")
	}
	h.restart()
	pacer := h.deps.WakePace.Pacer
	pacer.SetBoot(2)
	restored, err := pacer.Restore(*saved)
	if err != nil {
		t.Fatal(err)
	}
	pacer.Join(wakepace.Second)
	carried := pacer.Join(wakepace.Second)
	younger := pacer.Join(wakepace.Second)
	h.m.mu.Lock()
	h.m.keptPlace = restored
	returned := h.m.placeFor(carried, h.clock.Now())
	h.m.mu.Unlock()
	if returned == carried || !returned.Before(younger) || !returned.JoinedAt().Equal(saved.JoinedAt) {
		t.Fatal("the boot's carried place replaced the saved position instead of preserving it")
	}
	if !carried.Estimate().IsZero() {
		t.Fatal("the unused boot place still occupies the queue")
	}
}
