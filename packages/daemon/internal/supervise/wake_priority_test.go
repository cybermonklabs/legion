package supervise

import (
	"testing"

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

func TestSuspendedAndStoppedLaunchesKeepPositionAcrossPriorityChanges(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stop     bool
		fresh    bool
		charged  bool
		ownFirst bool
	}{
		{name: "controller suspension"},
		{name: "controller stop and phase retry", stop: true},
		{name: "fresh session", fresh: true},
		{name: "charged death retains First", charged: true},
		{name: "own First wins over kept Second", ownFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			pacer := h.deps.WakePace.Pacer
			// A charged death is the relaunch of a role whose own process died: the claim runs, and
			// the relaunch its death raises waits in the first queue over the dead process it
			// replaces. A charge set by hand on a claim that records no process is cleared by the
			// spawn's own claim write before it joins (NormalizeClaim), so the row reaches the charge
			// the way production does, at the cost of the one launch that runs the claim first.
			starts := 0
			if tc.charged {
				h.reach(StateReady)
				starts = 1
			}
			pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
			h.m.SetWakePriority(wakepace.Below, wakepace.Priority{ResolvedPriority: "P2", Seq: 1})
			if tc.charged {
				h.observe(runtime.Gone)
			} else {
				h.must(RequestSpawn{Claim: h.token})
			}
			original := waitingPlace(t, h.m)
			if tc.charged && (original.Queue() != wakepace.First || !h.claim().DeathCharged) {
				t.Fatalf("the charged death's relaunch waits in %s, charged %t; want the first queue before the suspension",
					original.Queue(), h.claim().DeathCharged)
			}
			joined := original.JoinedAt()
			if tc.stop {
				h.must(RequestStop{Claim: h.token, By: SuspendedByController})
				h.wantState(StateRetired)
			} else {
				h.must(RequestSuspend{Claim: h.token, By: SuspendedByController, Reason: "restart this agent"})
				h.wantState(StateSuspended)
			}
			if !original.Estimate().IsZero() {
				t.Fatal("a suspended launch still occupies the pacing queue")
			}
			if tc.charged && h.claim().DeathCharged {
				t.Fatal("the suspension did not clear the charged death")
			}
			// Stay suspended beyond the old turn. The kept position spends no turn
			// and survives a class change before the next launch is raised.
			h.clock.Advance(2 * (wakeInterval + wakePart))
			priority := wakepace.Priority{ResolvedPriority: "P0", Seq: 2}
			h.m.SetWakePriority(wakepace.P0, priority)
			pacer.Join(wakepace.P0, wakepace.Second, priority) // Spend the refilled burst.
			queue := wakepace.Second
			if tc.charged || tc.ownFirst {
				queue = wakepace.First
			}
			younger := pacer.Join(wakepace.P0, queue, priority)
			if tc.ownFirst {
				h.must(MessageMarked{Claim: h.token, At: h.clock.Now()})
			}
			if tc.fresh {
				h.must(RequestForgetSession{Claim: h.token, By: SuspendedByController})
			}
			if tc.stop {
				h.must(RequestRetry{Claim: h.token})
			} else {
				h.must(RequestResume{Claim: h.token, By: SuspendedByController})
			}
			returned := waitingPlace(t, h.m)
			if returned.Class() != wakepace.P0 || returned.Queue() != queue || !returned.Before(younger) || !returned.JoinedAt().Equal(joined) {
				t.Fatalf("returned place class %s queue %s joined %s estimates %s; younger %s; want old join and earlier turn in %s",
					returned.Class(), returned.Queue(), returned.JoinedAt(), returned.Estimate(), younger.Estimate(), queue)
			}
			h.advanceToTurn(h.m)
			h.wantStarts(h.token, starts+1)
			h.wantWakeLine(h.token, "keptPlace=true", "class=p0", "prioritySeq=2", "queue="+queue.String())
			let, out := returned.Let()
			if !out || !let.KeptPlace || !let.JoinedAt.Equal(joined) || let.ResolvedPriority != "P0" {
				t.Fatalf("returned launch lost its immutable kept-place record: %+v, out %t", let, out)
			}
			h.m.mu.Lock()
			kept := h.m.keptPlace
			h.m.mu.Unlock()
			if kept != nil {
				t.Fatal("the machine kept the position after its next let-out")
			}
		})
	}
}

func TestAnOperatorsRetryOfAStoppedKeptLaunchIsStillImmediate(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	h.must(RequestSpawn{Claim: h.token})
	h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
	younger := pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	before := h.clock.Now()
	h.must(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})
	h.wantStarts(h.token, 1)
	if !h.clock.Now().Equal(before) || h.m.View().WakeWaiting != nil {
		t.Fatal("the operator's retry waited for the kept place")
	}
	if _, out := younger.Let(); out {
		t.Fatal("the operator's unpaced retry spent a paced turn")
	}
	h.wantWakeLine(h.token, "paced=false", "keptPlace=true")
}

func TestMachinePriorityChangesMoveWaitingPlacesAndKeepLetOutMetadata(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	older := pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	h.must(RequestSpawn{Claim: h.token})
	place := waitingPlace(t, h.m)
	h.m.SetWakePriority(wakepace.P0, wakepace.Priority{ResolvedPriority: "P0", Seq: 10})
	if place.Queue() != wakepace.Second || place.Class() != wakepace.P0 || !place.Before(older) {
		t.Fatal("the machine's committed priority did not reclassify its waiting launch")
	}
	// An older observation cannot undo the latest applied priority.
	h.m.SetWakePriority(wakepace.Below, wakepace.Priority{ResolvedPriority: "P3", Seq: 9})
	if place.Class() != wakepace.P0 {
		t.Fatal("an older observation undid a committed priority change")
	}
	h.advanceToTurn(h.m)
	before, out := place.Let()
	if !out || before.PrioritySeq != 10 || before.ResolvedPriority != "P0" {
		t.Fatalf("launch let-out = %+v, out %t", before, out)
	}
	h.m.SetWakePriority(wakepace.Below, wakepace.Priority{ResolvedPriority: "P1", Seq: 11})
	if after, _ := place.Let(); after != before {
		t.Fatalf("the already-let-out launch changed from %+v to %+v", before, after)
	}
	h.wantWakeLine(h.token, "class=p0", "prioritySeq=10", "resolvedPriority=P0")
}

func TestALetOutKeptPlaceCannotBeKeptAgain(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	h.must(RequestSpawn{Claim: h.token})
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByController, Reason: "restart this agent"})
	h.must(RequestResume{Claim: h.token, By: SuspendedByController})
	returned := waitingPlace(t, h.m)
	// Let the pacer win, while the machine has not handled its wake event yet.
	// Binding none models that event still waiting in the supervisor's inbox.
	returned.Bind(nil)
	h.clock.Advance(wakeInterval + wakePart)
	if _, out := returned.Let(); !out {
		t.Fatal("the returned place did not have its turn")
	}
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByController, Reason: "suspend after the let-out"})
	younger := pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	h.must(RequestResume{Claim: h.token, By: SuspendedByController})
	fresh := waitingPlace(t, h.m)
	if !younger.Before(fresh) {
		t.Fatal("a place let out before the suspension was kept and used twice")
	}
}

func TestAKeptPlaceReturnedToAnIdlePacerKeepsItsOldJoinTime(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	h.must(RequestSpawn{Claim: h.token})
	joined := waitingPlace(t, h.m).JoinedAt()
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByController, Reason: "restart after the old turn"})
	h.clock.Advance(2 * (wakeInterval + wakePart))
	waited := h.clock.Now().Sub(joined)
	h.must(RequestResume{Claim: h.token, By: SuspendedByController})
	h.wantStarts(h.token, 1)
	h.wantWakeLine(h.token, "paced=true", "keptPlace=true", "waited=true", "waitedFor="+waited.String(), "turnsWaited=1")
}
