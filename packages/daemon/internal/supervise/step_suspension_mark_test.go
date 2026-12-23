package supervise

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The step preparation's suspension marks the claim (Claim.StepSuspended), and the decision that
// brings it back for the step's own agent clears it (revive): the one writer of the mark and the
// one clear of a resumed claim. The fault: the setter wrote false, so no start was ever left by the
// mark; or the clear was dropped, so a resumed claim carried a mark no suspension stood behind.
func TestAStepPreparationMarksTheClaimAndReviveClearsIt(t *testing.T) {
	t.Parallel()
	c := queuedClaim()
	c.SessionAgent = stepAgentA
	h := newHarnessOf(t, c)
	h.reach(StateIdle)
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true})
	h.wantState(StateSuspended)
	if got := h.claim(); !got.StepSuspended {
		t.Fatalf("the step-suspended claim is %+v, want StepSuspended set", got)
	}
	if stored := h.store.load(h.token); !stored.StepSuspended {
		t.Fatalf("the store holds %+v, want StepSuspended persisted", stored)
	}
	h.must(RequestRuleResume{Claim: testToken, Reason: "start row 9", Start: StartWork{Agent: keyAgentB}})
	if got := h.claim(); got.StepSuspended {
		t.Fatalf("after the start for the step's own agent the claim is %+v, want StepSuspended cleared", got)
	}
	if stored := h.store.load(h.token); stored.StepSuspended {
		t.Fatalf("the store holds %+v, want StepSuspended cleared", stored)
	}
}

// Every suspension other than the step preparation's leaves the mark false: a retirement, a
// restart's read of a claim left suspended (NormalizeClaim), a linger that meets a step-suspended
// claim at its own rank, and an operator's take-over of one all clear it. The fault: the mark
// outlived its suspension, so a start that names no agent finished without acting on a claim that
// was no longer suspended for a step.
func TestEveryOtherSuspensionLeavesTheStepMarkFalse(t *testing.T) {
	t.Parallel()

	t.Run("a retirement clears it", func(t *testing.T) {
		c := queuedClaim()
		c.SessionAgent = stepAgentA
		h := newHarnessOf(t, c)
		h.reach(StateIdle)
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true})
		h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
		h.wantState(StateRetired)
		if got := h.claim(); got.StepSuspended {
			t.Fatalf("the retired claim is %+v, want StepSuspended cleared", got)
		}
	})

	t.Run("NormalizeClaim clears a claim left suspended", func(t *testing.T) {
		left := &Claim{State: StateIdle, StepSuspended: true, SuspendedBy: SuspendedByDaemon}
		if _, changed := NormalizeClaim(left); !changed || left.StepSuspended {
			t.Fatalf("NormalizeClaim left %+v changed=%v, want the mark of a claim no longer suspended cleared", left, changed)
		}
		// Control: a claim the store shows still suspended keeps it.
		held := &Claim{State: StateSuspended, StepSuspended: true, SuspendedBy: SuspendedByDaemon}
		NormalizeClaim(held)
		if !held.StepSuspended {
			t.Fatalf("NormalizeClaim cleared the mark of a claim still suspended %+v", held)
		}
	})

	t.Run("a linger that meets a step-suspended claim clears it", func(t *testing.T) {
		c := queuedClaim()
		c.SessionAgent = stepAgentA
		h := newHarnessOf(t, c)
		h.reach(StateIdle)
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true})
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "the tree lingers"})
		if got := h.claim(); got.State != StateSuspended || got.StepSuspended {
			t.Fatalf("after the linger the claim is %+v, want it suspended with StepSuspended cleared", got)
		}
	})

	t.Run("an operator's take-over of a step-suspended claim clears it", func(t *testing.T) {
		c := queuedClaim()
		c.SessionAgent = stepAgentA
		h := newHarnessOf(t, c)
		h.reach(StateIdle)
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true})
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator holds it"})
		if got := h.claim(); got.StepSuspended || got.SuspendedBy != SuspendedByOperator {
			t.Fatalf("after the operator's take-over the claim is %+v, want it the operator's with StepSuspended cleared", got)
		}
	})
}

// A step preparation's suspension that reaches a claim in a turn behind a held idle release takes
// that release over with its mark, so the turn ends suspended for the step's own agent; an
// operator's take-over of a held step suspension clears the mark, so the operator's suspension lands
// unmarked. The fault: the step suspension behind the release changed nothing, so the turn ended
// unmarked and a no-agent resume ran the other agent's session; or the operator's take-over kept the
// mark, so its suspension landed as a step's.
func TestAHeldStepSuspensionCarriesItsMarkAndATakeoverClearsIt(t *testing.T) {
	t.Parallel()

	t.Run("a step suspension behind a held release lands marked", func(t *testing.T) {
		c := queuedClaim()
		c.SessionAgent = stepAgentA
		h := newHarnessOf(t, c)
		h.reach(StateWorking)
		if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByReleased, Reason: "its idle pod was released"}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the released suspension mid-turn = %v, want it held", err)
		}
		if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the step suspension mid-turn = %v, want it held", err)
		}
		h.must(StreamTurnEnd{Claim: h.token})
		h.wantState(StateSuspended)
		if got := h.claim(); !got.StepSuspended {
			t.Fatalf("after the turn the claim is %+v, want it suspended with StepSuspended set", got)
		}
	})

	t.Run("an operator's take-over of a held step suspension lands unmarked", func(t *testing.T) {
		c := queuedClaim()
		c.SessionAgent = stepAgentA
		h := newHarnessOf(t, c)
		h.reach(StateWorking)
		if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the step suspension mid-turn = %v, want it held", err)
		}
		if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator holds it"}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the operator's suspension mid-turn = %v, want it held", err)
		}
		h.must(StreamTurnEnd{Claim: h.token})
		h.wantState(StateSuspended)
		if got := h.claim(); got.StepSuspended || got.SuspendedBy != SuspendedByOperator {
			t.Fatalf("after the turn the claim is %+v, want it the operator's with StepSuspended cleared", got)
		}
	})

	t.Run("a daemon linger meeting a held step suspension clears the mark", func(t *testing.T) {
		c := queuedClaim()
		c.SessionAgent = stepAgentA
		h := newHarnessOf(t, c)
		h.reach(StateWorking)
		if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the step suspension mid-turn = %v, want it held", err)
		}
		if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "the tree lingers"}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the linger mid-turn = %v, want it held", err)
		}
		h.must(StreamTurnEnd{Claim: h.token})
		h.wantState(StateSuspended)
		if got := h.claim(); got.StepSuspended {
			t.Fatalf("after the turn the claim is %+v, want the linger to have cleared the step mark; the mark must not depend on timing", got)
		}
	})
}

// A running claim that records no agent takes the start's agent as that session's once the task
// reached the session: the listener stored its publish for the claim's own session
// (taskPublished), not before the adoption and the publish run. A publish that fails records
// nothing, so the agent is never recorded for a task that reached no session. The control, a
// stored publish, records it, and so does a take the agent wrote before the publish's answer
// reached the machine, in each place that answer can find it: in the turn that took it, after
// that turn's end, and after a turn that ended on the provider's failure. The fault: the agent was
// recorded before the publish went out, so a failed send left it recorded for a task the session
// never saw.
func TestTheAgentIsRecordedOnlyOnceTheTaskReachedItsSession(t *testing.T) {
	t.Parallel()
	task := RequestDeliver{Claim: testToken, ID: "outbox:30", Task: "carry the work on", Phase: phase.Implementing,
		Generation: 1, Agent: keyAgentB}
	readyHarness := func(t *testing.T) *harness {
		t.Helper()
		h := newBareHarness(t)
		if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		return h
	}
	wantAgent := func(t *testing.T, h *harness, after string) {
		t.Helper()
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after %s the claim records agent %q, want %q", after, got.SessionAgent, keyAgentB)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after %s, want %q", stored.SessionAgent, after, keyAgentB)
		}
	}
	// takenInFlight delivers the task with its publish held at the listener's door, lets the agent
	// write the card of the message it stores while the publish is in flight, runs between, and then
	// lets the publish answer.
	takenInFlight := func(t *testing.T, h *harness, between ...Event) {
		t.Helper()
		gate := h.tasks.holdPublishes()
		h.tasks.storeNextAs("event-30")
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		waitFor(t, "the publish", gate.entered)
		for _, ev := range append([]Event{StreamTurnStart{Claim: testToken}, StreamCardTaken{Claim: testToken, EventID: "event-30"}}, between...) {
			if err := h.m.Handle(h.ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		gate.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	}

	t.Run("a failed publish records no agent", func(t *testing.T) {
		h := readyHarness(t)
		h.tasks.answerWith(func(taskPublish) (string, error) { return "", errors.New("the listener refused the publish") })
		_ = h.handle(task)
		h.wantPrompts(1)
		if got := h.claim(); got.SessionAgent != "" {
			t.Fatalf("after a failed publish the claim records agent %q, want none", got.SessionAgent)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != "" {
			t.Fatalf("the store holds agent %q after a failed publish, want none", stored.SessionAgent)
		}
	})

	t.Run("control: a stored publish records the agent", func(t *testing.T) {
		h := readyHarness(t)
		h.must(task)
		h.wantPrompts(1)
		wantAgent(t, h, "the stored publish")
	})

	t.Run("a take before the publish's answer records the agent", func(t *testing.T) {
		h := readyHarness(t)
		takenInFlight(t, h)
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatalf("the task after the publish's answer named the card already taken = %+v, want it taken", p)
		}
		wantAgent(t, h, "the take that came before the publish's answer")
	})

	t.Run("a take whose turn ended before the publish's answer records the agent", func(t *testing.T) {
		h := readyHarness(t)
		takenInFlight(t, h,
			StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "stop", Generation: h.generation()},
			StreamTurnEnd{Claim: testToken})
		wantAgent(t, h, "the take whose turn ended before the publish's answer")
	})

	t.Run("a take whose turn ended in a provider error before the publish's answer records the agent", func(t *testing.T) {
		h := readyHarness(t)
		takenInFlight(t, h,
			StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()},
			StreamTurnEnd{Claim: testToken})
		if p := h.pending(); p.ID != task.ID || !p.ConfirmedAt.IsZero() {
			t.Fatalf("the task after the provider error = %+v, want %s kept, its take given back", p, task.ID)
		}
		wantAgent(t, h, "the take whose turn ended in a provider error")
	})
}

// A suspension weaker than a step-suspended claim's own leaves both the suspender and the step mark:
// an idle release's stop or a project pause's stop reaches a claim the step preparation suspended as
// the daemon, and neither takes it over, so the mark it exists for stands (Claim.StepSuspended). The
// fault: the mark was cleared although the suspender stayed the daemon's, and a retro wake then
// resumed the claim into the other agent's session.
func TestAWeakerSuspensionLeavesTheStepMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pause int64
	}{
		{name: "an idle release's stop", pause: 0},
		{name: "a project pause's stop", pause: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			pause := &pauseFlag{}
			h.deps.Paused = pause.Paused
			c := queuedClaim()
			c.SessionAgent = stepAgentA
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateIdle)
			h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true})
			if tc.pause != 0 {
				// Open the pause now the claim is up and suspended, so its stop reaches suspendedAgain
				// rather than being refused as a pause the resume already ended (pauseStopEnded), and
				// its launch was not held while it came up.
				pause.set(tc.pause)
			}
			h.must(RequestSuspend{Claim: h.token, By: SuspendedByReleased, Reason: "a weaker stop", Pause: tc.pause})
			if got := h.claim(); !got.StepSuspended || got.SuspendedBy != SuspendedByDaemon {
				t.Fatalf("after %s the claim is %+v, want it still daemon-suspended with the step mark", tc.name, got)
			}
		})
	}
}

// A held step suspension's source and mark are kept against a weaker stop that lands rather than
// being held, on the paths a Released stop reaches a claim the step preparation suspended mid-turn
// (suspendRequest): here the runtime refuses the held stop and it is retried while the claim is idle,
// and a released stop lands over it. The claim stays suspended for its step's own agent
// (Claim.StepSuspended) rather than reading the released source with no mark. The fault: the released
// stop cleared the step mark and took the source, and a resume that names no agent then ran the
// other agent's session.
func TestAHeldStepSuspensionIsKeptAgainstAWeakerStopThatLands(t *testing.T) {
	t.Parallel()
	c := queuedClaim()
	c.SessionAgent = stepAgentA
	h := newHarnessOf(t, c)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the step suspension mid-turn = %v, want it held", err)
	}
	h.rt.FailSuspend(errBoom)
	if err := h.handle(StreamTurnEnd{Claim: h.token}); !errors.Is(err, errBoom) {
		t.Fatalf("the turn's end with a failing stop = %v, want the runtime's error", err)
	}
	h.wantState(StateIdle)
	h.rt.FailSuspend(nil)
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByReleased, Reason: "its idle pod was released"})
	if got := h.claim(); got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || !got.StepSuspended {
		t.Fatalf("after the released stop the claim is %+v, want it still daemon-suspended with the step mark", got)
	}
}

// The stop over a process the daemon found gone keeps a held step suspension's source and mark
// (holdSuspension's dead-process branch, suspendOverADeadProcess). The held step suspension is held
// through Handle — a daemon step suspension held for the turn's end — and only the gone verdict is
// set in memory: the harness cannot compose that through events, since a process-gone report on a
// held suspension lands it through endHeld rather than leaving the claim working over the dead
// process. A weaker released stop then reaches holdSuspension, which decides it over the dead
// process; the claim stays daemon-suspended for its step's own agent with the mark. The fault: the
// released stop cleared the mark and took the source.
func TestAStopOverADeadProcessKeepsAHeldStepSuspension(t *testing.T) {
	t.Parallel()
	c := queuedClaim()
	c.SessionAgent = stepAgentA
	h := newHarnessOf(t, c)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the step suspension mid-turn = %v, want it held", err)
	}
	h.m.mu.Lock()
	h.m.processGone = true
	h.m.mu.Unlock()
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByReleased, Reason: "its idle pod was released"})
	if got := h.claim(); got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || !got.StepSuspended {
		t.Fatalf("after the released stop over the dead process the claim is %+v, want it still daemon-suspended with the step mark", got)
	}
}

// A project pause's stop of a claim with a held step suspension is taken over by that hold rather
// than landing: suspendRequest returns the held request unchanged in its one branch for a hold and a
// step suspension, so the kept request carries no pause, holdSuspendUntilReady holds it, and no pause
// stop is recorded. The step hold keeps no pause for the project's resume to drop, so the held step
// suspension survives the resume (dropEndedPauseHold) and lands at the agent's ready, suspending the
// claim for its step's own agent. It is driven through Handle so dropEndedPauseHold runs at the
// resume and the hold lands at ready. The fault: the pause was copied onto the step hold, which
// recorded a pause stop the resume could not close and dropped the step hold when the pause ended.
func TestAPauseStopOverAHeldStepSuspensionIsTakenOverAndSurvivesTheResume(t *testing.T) {
	t.Parallel()
	c := queuedClaim()
	c.SessionAgent = stepAgentA
	h, flag, stops := pauseHarness(t, c)
	suspendedBy(h, SuspendedByDaemon)
	h.must(RequestRuleResume{Claim: h.token, Reason: "it owns its issue's phase"})
	h.wantState(StateLaunching)
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its next work is another agent's", StepSuspend: true}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the step suspension on the launching claim = %v, want it held", err)
	}
	flag.set(7)
	if err := h.handle(pauseStop(h.token, 7)); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the pause's stop over the held step suspension = %v, want it held and taken over", err)
	}
	if n := len(stops.made()); n != 0 {
		t.Fatalf("the pause's stop recorded %d stops, want none: the step hold took it over", n)
	}
	if pause, held := h.heldPause(); !held || pause != 0 {
		t.Fatalf("after the pause's stop the hold names pause %d (held %v), want the step hold, naming no pause", pause, held)
	}
	flag.set(0)
	h.must(ResumePause{Claim: h.token, Pause: 7})
	if _, held := h.heldPause(); !held {
		t.Fatalf("the project's resume dropped the held step suspension")
	}
	h.connect()
	h.register()
	h.ready()
	if got := h.claim(); got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || !got.StepSuspended {
		t.Fatalf("after the agent is ready the claim is %+v, want it suspended for its step's own agent with the mark", got)
	}
	stops.wantStops(t)
}

// A step preparation's suspension names the daemon; the machine refuses one from any other source
// (suspendRequest), since only the daemon's keeps the step's session for its own agent. The fault:
// an operator's or the controller's suspension could set the mark, which the fence reads before
// their hold is answered.
func TestAStepSuspensionIsRefusedFromANonDaemonSource(t *testing.T) {
	t.Parallel()
	for _, by := range []SuspendSource{SuspendedByOperator, SuspendedByController, SuspendedByReleased} {
		t.Run(string(by), func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			err := h.handle(RequestSuspend{Claim: h.token, By: by, Reason: "a step suspension from the wrong source", StepSuspend: true})
			if err == nil || !strings.Contains(err.Error(), "a step preparation's suspension names source") {
				t.Fatalf("a step suspension from %s = %v, want it refused", by, err)
			}
		})
	}
}
