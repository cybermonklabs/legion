package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
}

// A running claim that records no agent takes the start's agent as that session's at the send's
// confirmation, not before it: a send whose working copy line will not compose records nothing, so
// the agent is never recorded for a task that reaches no session. The control, the answer moving and
// the send going out, records the agent. The fault: the agent was recorded before the send, so a
// refused working copy left it recorded for a task the session never saw.
func TestTheAgentIsRecordedOnlyWhenTheSendIsConfirmed(t *testing.T) {
	t.Parallel()
	answer := &workingCopyAnswer{err: errors.New("the news the task held does not decode")}
	h := newBareHarness(t)
	h.deps.WorkingCopy = answer.answer
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	task := RequestDeliver{Claim: testToken, ID: "outbox:30", Task: workingCopyTask(leftDirectory),
		Phase: phase.Implementing, Generation: 1, Agent: keyAgentB}

	if err := h.handle(task); err == nil {
		t.Fatalf("the send whose working copy answer failed answered nil, want the answer's error")
	}
	h.wantPrompts(0)
	if got := h.claim(); got.SessionAgent != "" {
		t.Fatalf("the claim records agent %q after a send that reached no session, want none", got.SessionAgent)
	}
	if stored := h.store.load(h.token); stored.SessionAgent != "" {
		t.Fatalf("the store holds agent %q after a failed send, want none", stored.SessionAgent)
	}

	answer.moves(movedDirectory, nil)
	h.observe(runtime.Alive)
	h.wantPrompts(1)
	if got := h.claim(); got.SessionAgent != keyAgentB {
		t.Fatalf("after the send went out the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
	}
	if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
		t.Fatalf("the store holds agent %q after the send, want %q", stored.SessionAgent, keyAgentB)
	}
}
