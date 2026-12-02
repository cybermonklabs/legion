package supervise

import (
	"testing"
)

// A take-back the store refuses where a parked relaunch lets the claim's process go — the wake's
// turn (runWake) — gives the credit back: the relaunch made no take-back where it was decided, the
// process running on until its turn (replaceNow), and the take-back its turn makes first is
// refused, so that turn returns having started nothing — with the credit the wake was admitted
// on, which the end of that decision gives back (endRefreshLane, dispatch://INFRA-2712 R1).
//
// Here the task is taken before the refresh is posted, so the take stands over the wait
// (taskTheAgentTook). The refusal writes nothing of the claim, the mark of whatever relaunch last
// ran included, which this case reads before the tail (PluginRelaunchFor, wantTakeBackRefused).
func TestATakeBackTheStoreRefusesAtTheRelaunchsWakeTurnGivesTheCreditBack(t *testing.T) {
	gate := newFakeAdmitter()
	h := pacedTakeHarness(t, wakeRate, func(d *Deps) { d.RefreshGate = gate })
	h.reach(StateIdle)
	kept := h.locator()
	h.taskTheAgentTook()
	h.m.deps.PluginContract = testTakeContract + 1

	// The pass's own admission, as refreshPass makes it (refreshStalePlugins in internal/daemon,
	// StalePlugin.Credit).
	credit2 := gate.Admit()
	if credit2 == nil {
		t.Fatal("the sweep pass was refused its credit, want it granted")
	}
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep", Credit: credit2})
	waiting := h.wantWaitingWake(WakePluginRefresh)
	if p := h.pending(); !p.awaitsStart() {
		t.Fatalf("the task after the park is %+v, want its take standing: the park makes no take-back", p)
	}
	h.store.fail("PutDelivery", errBoom)
	h.advance(waiting.At.Sub(h.clock.Now()))

	if got := h.claim(); got.PluginRelaunchFor != 0 {
		t.Fatalf("PluginRelaunchFor after the refused take-back = %d, want 0: only a launch that starts a process writes the mark", got.PluginRelaunchFor)
	}
	h.wantTakeBackRefused(gate, kept, "the take-back the store refused at the refresh's turn")
}
