package admit

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A role an operator or the controller stopped (supervise.RequestStop, Asked) is left queued with its session and its
// given entry kept, and with no stop row in the outbox. A fact's pass and the admission pass must not send it its
// entry again. The control in each case is the same claim one entry behind: the route sends that one its entry, so the
// check can fail.
func TestNativeStopOwedEntryStartsNoStoppedRole(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name         string
		synchronized bool
	}{
		{name: "legacy engine", synchronized: false},
		{name: "task synchronize engine", synchronized: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			t.Run("phase worker", func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				stopped := convergeRow{
					name: "a natively stopped phase worker", root: "LEGION-960", key: "LEGION-961", stands: phase.Testing,
					claimed: true, state: supervise.StateQueued, given: seededEntry, holdsTask: true,
					why: "the stop left the claim queued with its session, its task and the entry it was given; nothing owes it that entry again",
				}
				owed := stopped
				owed.name, owed.root, owed.key, owed.given = "a queued phase worker one entry behind", "LEGION-962", "LEGION-963", seededEntry-1
				owed.why = "the control: the same queued claim one entry behind is sent its entry"
				for _, row := range []convergeRow{stopped, owed} {
					seedConvergeRow(t, pool, row)
				}
				cases := []convergeCase{
					{key: stopped.key, role: claim.RoleTester, why: stopped.why},
					{key: owed.key, role: claim.RoleTester, started: true, why: owed.why},
				}
				admission := quiet(t, 2)
				if mode.synchronized {
					admission.engine.UseTaskSynchronize()
				}

				applyConvergence(t, pool, admission, cases, "catch-up", "native-stop-worker-pass", otherIssueFact())
				assertConverged(t, pool, cases)

				written := startsNow(t, pool, cases)
				applyConvergence(t, pool, admission, cases, "controller", "native-stop-worker-tick", intake.ControllerTick{})
				assertNoSecondStart(t, pool, cases, written)
				if starts := convergeStarts(t, pool, stopped.key); len(starts) != 0 {
					t.Fatalf("the start rows of the stopped %s = %+v after a fact's pass and a tick, want none: %s", stopped.key, starts, stopped.why)
				}
			})
			t.Run("root architect", func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				const stoppedRoot, owedRoot = "LEGION-964", "LEGION-965"
				stopped := architectSweepRoot(stoppedRoot)
				stopped.state, stopped.given = supervise.StateQueued, seededEntry
				owed := architectSweepRoot(owedRoot)
				owed.state = supervise.StateQueued
				seedArchitectSweepRoot(t, pool, stopped)
				seedArchitectSweepRoot(t, pool, owed)
				admission := quiet(t, 2)
				if mode.synchronized {
					admission.engine.UseTaskSynchronize()
				}

				applyFactPass(t, pool, admission, "native-stop-architect-pass")
				control := architectSweepStarts(t, pool, owedRoot)
				if len(control) != 1 || control[0].entry != seededEntry || control[0].task == "" {
					t.Fatalf("the architect starts of the control %s = %+v, want the one start of entry %d a fact's pass sends a queued architect one entry behind",
						owedRoot, control, seededEntry)
				}
				if starts := architectSweepStarts(t, pool, stoppedRoot); len(starts) != 0 {
					t.Fatalf("the architect starts of the stopped %s after a fact's pass = %+v, want none: the stop left it queued with the entry it was given (workflow.OwedEntry)",
						stoppedRoot, starts)
				}

				if _, err := applyRankedFact(t, context.Background(), pool, "controller", "native-stop-architect-tick", intake.ControllerTick{}, engineStub{}, admission); err != nil {
					t.Fatalf("apply the controller tick: %v", err)
				}
				if starts := architectSweepStarts(t, pool, stoppedRoot); len(starts) != 0 {
					t.Fatalf("the architect starts of the stopped %s after a tick = %+v, want none: the stop left it queued with the entry it was given (workflow.OwedEntry)",
						stoppedRoot, starts)
				}
				if again := architectSweepStarts(t, pool, owedRoot); len(again) != 1 || again[0] != control[0] {
					t.Fatalf("the architect starts of the control %s after a tick = %+v, want the one the fact's pass wrote", owedRoot, again)
				}
			})
		})
	}
}
