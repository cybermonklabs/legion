package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestALiveRecoveryReadRestoresTheTurnItsFalseDeathClosed(t *testing.T) {
	t.Parallel()
	r := newOnItsWayRig(t)
	h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
	before := h.m.Claim()
	h.st.launchErr = treelifecycle.ErrLifecycleClosed
	if err := h.m.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *before.Locator, Kind: runtime.Gone, At: h.clock.Now(),
	}}); !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
		t.Fatalf("death's relaunch = %v, want the closed lifecycle's refusal", err)
	}
	dead := h.m.Claim()
	if dead.ProcessEndedAt().IsZero() || dead.ProcessEnded.TurnClosedAt.IsZero() ||
		!dead.DeathCharged || h.m.View().WakeWaiting != nil {
		t.Fatalf("the refused relaunch did not leave a recorded false death with a closed turn: %+v", dead)
	}

	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
	if got := h.m.ReadProcess(r.ctx); got != supervise.ProcessRuns {
		t.Fatalf("recovery read = %s, want a running process", got)
	}
	stored, found, err := r.st.ReadClaim(r.ctx, before.Token)
	r.must("the claim after the live recovery read", err)
	if !found {
		t.Fatal("the recovery read lost the claim")
	}
	for whose, c := range map[string]supervise.Claim{"machine": h.m.Claim(), "store": stored} {
		if c.ProcessEnded != (supervise.EndedProcess{}) || !c.LastTurnStart.Equal(before.LastTurnStart) ||
			!c.LastTurnEnd.Equal(before.LastTurnEnd) {
			t.Errorf("%s retained the false process end or its turn close: end=%+v turn=%s..%s, want the original turn %s..%s",
				whose, c.ProcessEnded, c.LastTurnStart, c.LastTurnEnd, before.LastTurnStart, before.LastTurnEnd)
		}
	}
	r.wantSlot("the recovery read found the same process alive", "working", before.LastTurnStart)
}

func TestALiveRecoveryReadClearsAnUnchargedEndAfterItsReplacementIsRefused(t *testing.T) {
	t.Parallel()
	r := newOnItsWayRig(t)
	h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
	before := h.m.Claim()
	h.handle(supervise.StallBackstop{Claim: before.Token, Bound: time.Minute,
		Deadline: before.Step.LastStep().Add(time.Minute), Step: before.Step})
	h.parked()
	h.observe(runtime.Gone, nil)
	dead := h.m.Claim()
	if dead.ProcessEndedAt().IsZero() || dead.DeathCharged || dead.EndedWork.Died {
		t.Fatalf("the gone observation under a replacement did not leave only an uncharged end: %+v", dead)
	}
	h.st.launchErr = treelifecycle.ErrLifecycleClosed
	h.runWake()
	after := h.m.Claim()
	if h.m.View().WakeWaiting != nil || !after.OwedStartSince().IsZero() {
		t.Fatal("the closed lifecycle left the replacement on its way")
	}

	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
	if got := h.m.ReadProcess(r.ctx); got != supervise.ProcessRuns {
		t.Fatalf("recovery read = %s, want a running process", got)
	}
	stored, found, err := r.st.ReadClaim(r.ctx, before.Token)
	r.must("the uncharged end after the live recovery read", err)
	if !found {
		t.Fatal("the recovery read lost the claim")
	}
	for whose, c := range map[string]supervise.Claim{"machine": h.m.Claim(), "store": stored} {
		if c.ProcessEnded != (supervise.EndedProcess{}) || !c.LastTurnStart.Equal(before.LastTurnStart) ||
			!c.LastTurnEnd.Equal(before.LastTurnEnd) {
			t.Errorf("%s retained an end for the live process: end=%+v turn=%s..%s, want the original turn %s..%s",
				whose, c.ProcessEnded, c.LastTurnStart, c.LastTurnEnd, before.LastTurnStart, before.LastTurnEnd)
		}
	}
	r.wantSlot("the recovery read found an uncharged end was false", "working", before.LastTurnStart)
}
