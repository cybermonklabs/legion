package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAPausesEndOfAWorkerOwesItsLaunchOnlyForAHeldLaunchAChargedDeathOrAnUnconfirmedTask(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	for _, tc := range []struct {
		name  string
		reach func(h *harness)
		owed  bool
	}{
		{name: "a launch under way", owed: true, reach: func(h *harness) {
			h.must(RequestSpawn{Claim: h.token})
			h.wantStarts(h.token, 1)
			h.wantState(StateLaunching)
		}},
		{name: "an unconfirmed task", owed: true, reach: func(h *harness) {
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1"})
			if p := h.pending(); !p.ConfirmedAt.IsZero() {
				h.t.Fatalf("the delivered task is %+v, want it unconfirmed: the case's own premise", p)
			}
		}},
		{name: "a charged death", owed: true, reach: func(h *harness) {
			h.reach(StateReady)
			queueAhead(h, 1)
			h.observe(runtime.Gone)
			h.wantWaitingWake(WakeLaunch)
			h.restart()
			if c := h.claim(); c.Locator == nil || !c.DeathCharged || c.Pending != nil {
				h.t.Fatalf("the restored claim records %+v, want a charged death with a locator and no task: the case's own premise", c)
			}
		}},
		{name: "a dead turn over a confirmed task", owed: true, reach: func(h *harness) {
			h.workingOnATask("implement the plan")
			deadTurn(h)
			if c := h.claim(); c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || c.DeathCharged {
				h.t.Fatalf("the dead turn's claim records %+v, want a confirmed task and no charged death: the case's own premise", c)
			}
		}},
		{name: "control: ready with no task", reach: func(h *harness) {
			h.reach(StateReady)
		}},
		{name: "control: registered with no task", reach: func(h *harness) {
			h.reach(StateRegistered)
			noDebtPremise(h)
		}},
		{name: "control: a dead turn with no task", reach: func(h *harness) {
			h.reach(StateReady)
			h.must(StreamTurnStart{Claim: h.token})
			h.wantState(StateWorking)
			deadTurn(h)
			noDebtPremise(h)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owed := &owedLaunches{}
			h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate), owed.deps)
			tc.reach(h)
			flag.set(pause)

			if err := h.handle(pauseEnd(h.token, pause)); err != nil {
				t.Fatal(err)
			}
			h.advance(0)

			h.wantState(StateQueued)
			owed.want(t, pause, tc.owed)
		})
	}
}

func deadTurn(h *harness) {
	h.t.Helper()
	h.m.mu.Lock()
	h.m.processGone = true
	dead := h.m.deadTurn()
	h.m.mu.Unlock()
	if !dead {
		h.t.Fatalf("the claim is %s after its process went, want a dead turn: the case's own premise", h.state())
	}
}

func noDebtPremise(h *harness) {
	h.t.Helper()
	h.m.mu.Lock()
	met := h.m.launchMet()
	h.m.mu.Unlock()
	if c := h.claim(); c.Pending != nil || c.DeathCharged || met {
		h.t.Fatalf("the %s claim records task %+v, charged death %t and a held launch %t, want none: the case's own premise",
			c.State, c.Pending, c.DeathCharged, met)
	}
}
