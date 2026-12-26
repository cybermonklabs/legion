package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestASettledRefreshAndTheControllerKeepTheirReplacementPolicy(t *testing.T) {
	t.Parallel()
	t.Run("settled", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		r.reportActivity()

		r.pass("sweep")

		r.wantWaitingWake(WakePluginRefresh)
	})
	for _, state := range []ClaimState{StateReady, StateWorking} {
		t.Run("controller-"+string(state), func(t *testing.T) {
			h, _ := gatedHarness(t, wakeRate)
			h.deps.PluginContract = refreshContract
			c := stalePluginClaim(controllerClaim(), staleContract)
			c.State = state
			if state == StateWorking {
				c.Pending = &Delivery{ID: "delivery-1", Task: controllerStart, QueuedAt: epoch, DeliveredAt: epoch, ConfirmedAt: epoch}
			}
			controller := h.machineFor(c)
			h.must(RequestSpawn{Claim: h.token})

			h.mustPostTo(controller, StalePlugin{Claim: c.Token, Trigger: "sweep"})

			h.wantStarts(c.Token, 1)
		})
	}
	t.Run("no-process", func(t *testing.T) {
		h, _ := refreshRetryArmed(t)
		queueAhead(h, 4)
		h.advance(testProbe)
		h.wantWaitingWake(WakePluginRefresh)

		h.advanceToTurn(h.m)

		h.wantStarts(h.token, 2)
	})
}

func TestAHeldRefreshPreservesOrdinarySessionLifecycle(t *testing.T) {
	t.Parallel()
	t.Run("a settled report's decision", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		r.reportActivity("async-job")
		r.mark()
		r.pass("sweep")
		r.wantNothingReplaced()
		r.reportActivity()

		r.pass("sweep")

		r.wantWaitingWake(WakePluginRefresh)
	})
	t.Run("the relaunch", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.deps.PluginContract = refreshContract
		h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = refreshContract, true
		h.reportActivity("async-job")
		h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
		generation := h.generation()

		h.observe(runtime.Gone)
		h.relaunched()

		if got := h.generation(); got != generation+1 {
			t.Fatalf("the relaunched generation = %d, want %d", got, generation+1)
		}
	})
	t.Run("the daemon ends the session", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		r.reportActivity("async-job")
		r.mark()
		r.pass("sweep")
		r.wantNothingReplaced()

		r.must(RequestEnd{Claim: r.token, Reason: "the issue left the workflow"})

		r.wantState(StateQueued)
		if c := r.claim(); c.Locator != nil {
			t.Fatalf("the ended session keeps the process %+v, want none", c.Locator)
		}
	})
	t.Run("the turn's end", func(t *testing.T) {
		r := newHoldRig(t, StateReady)
		r.m.deps.PluginContract = r.claim().PluginContract
		r.must(RequestDeliver{Claim: r.token, Task: "implement the plan", Row: 7})
		r.wantPrompts(1)
		r.must(StreamTurnStart{Claim: r.token})
		r.m.deps.PluginContract = refreshContract
		r.pass("sweep")

		r.mustQuiet(StreamTurnEnd{Claim: r.token})

		r.wantState(StateIdle)
	})
	t.Run("a registration on this daemon's contract", func(t *testing.T) {
		r := newHoldRig(t, StateWorking)
		r.pass("sweep")

		if err := r.handle(RequestRegister{Claim: r.token, Generation: r.generation(), Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: refreshContract}); err != nil {
			t.Fatalf("the re-registration on this daemon's contract = %v, want it accepted", err)
		}

		r.wantState(StateWorking)
		if got := r.claim().PluginContract; got != refreshContract {
			t.Fatalf("the registered contract = %d, want %d", got, refreshContract)
		}
	})
}
