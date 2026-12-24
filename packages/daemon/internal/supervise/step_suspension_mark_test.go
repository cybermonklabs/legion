package supervise

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

func TestTheAgentIsRecordedOnlyOnceThePromptIsAcknowledged(t *testing.T) {
	t.Parallel()
	task := RequestDeliver{Claim: testToken, ID: "outbox:30", Task: "carry the work on", Phase: phase.Implementing,
		Generation: 1, Agent: keyAgentB}

	t.Run("a refused prompt records no agent", func(t *testing.T) {
		h := newBareHarness(t)
		if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		h.conn.FailPrompt(errors.New("the agent refused the prompt"))
		_ = h.handle(task)
		h.wantPrompts(1)
		if got := h.claim(); got.SessionAgent != "" {
			t.Fatalf("after a refused prompt the claim records agent %q, want none", got.SessionAgent)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != "" {
			t.Fatalf("the store holds agent %q after a refused prompt, want none", stored.SessionAgent)
		}
	})

	t.Run("control: an acknowledged prompt records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		h.must(task)
		h.wantPrompts(1)
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the acknowledged prompt the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after the acknowledged prompt, want %q", stored.SessionAgent, keyAgentB)
		}
	})

	t.Run("an acknowledgement after its turn started records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		waitFor(t, "the send", gated.entered)
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatalf("start the task's turn: %v", err)
		}
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatalf("the task after the turn started with the send in flight = %+v, want it confirmed", p)
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the turn-first acknowledgement the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after the turn-first acknowledgement, want %q", stored.SessionAgent, keyAgentB)
		}
	})

	t.Run("an acknowledgement after its turn ended records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		waitFor(t, "the send", gated.entered)
		for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
			if err := h.m.Handle(h.ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the acknowledgement that followed its turn the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q, want %q", stored.SessionAgent, keyAgentB)
		}
	})

	t.Run("a prompt result before the acknowledgement records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		sent := waitFor(t, "the send", gated.entered)
		if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true}); err != nil {
			t.Fatalf("the prompt result: %v", err)
		}
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the prompt result the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after the prompt result, want %q", stored.SessionAgent, keyAgentB)
		}
	})

	t.Run("a prompt result with a provider error records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		sent := waitFor(t, "the send", gated.entered)
		if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529}); err != nil {
			t.Fatalf("the prompt result with a provider error: %v", err)
		}
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the provider-error result the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after the provider-error result, want %q", stored.SessionAgent, keyAgentB)
		}
	})
}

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
				pause.set(tc.pause)
			}
			h.must(RequestSuspend{Claim: h.token, By: SuspendedByReleased, Reason: "a weaker stop", Pause: tc.pause})
			if got := h.claim(); !got.StepSuspended || got.SuspendedBy != SuspendedByDaemon {
				t.Fatalf("after %s the claim is %+v, want it still daemon-suspended with the step mark", tc.name, got)
			}
		})
	}
}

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
