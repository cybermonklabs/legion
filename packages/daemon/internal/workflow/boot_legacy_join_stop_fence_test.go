package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestTheBootsLegacyJoinSettleStartsNoWorkerAStopFenced(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop bool
	}{
		{name: "a stop fenced the worker", stop: true},
		{name: "control: no stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, attempt := legacyImplementerStart(t)
			f.engine.UseTaskSynchronize()
			key := f.issue.Key
			assertWaits(t, tasksOf(t, f.pool, f.engine, key), "d", stepPlace(1), record.StepWaitJoin)
			assertNothingStarted(t, f.pool, key, "d", stepPlace(1))
			worker := agentClaim(t, key, "impl-d")
			seedQueuedRoleClaim(t, f.pool, f.issue.Tree, key, claim.RoleImplementer, worker)
			var stop int64
			if tc.stop {
				stop = stopAboveEveryRow(t, f.pool, worker)
			}

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(f.pool), "daemon", "boot:LEGION:1",
				intake.DaemonBooted{Boot: 1}, f.engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}

			starts := slices.DeleteFunc(fenceStartsOf(t, f.pool, key, claim.RoleImplementer), func(start fenceStart) bool {
				return start.request.PlanTask != "d"
			})
			if !tc.stop {
				if len(starts) != 1 || starts[0].request.Claim != worker {
					t.Fatalf("the boot's legacy-join settle queued the start rows %v for task d's implementer, want one naming %s: "+
						"the control shows the settle writes a start for the claim the other case fences", startRowIDs(starts), worker)
				}
				assertRecoveredImplementationStart(t, f, attempt)
				return
			}
			if len(starts) != 0 {
				claims := make([]claim.Token, 0, len(starts))
				for _, start := range starts {
					claims = append(claims, start.request.Claim)
				}
				t.Fatalf("the boot's legacy-join settle queued the start rows %v naming the claims %v for task d's implementer %s, which the stop at row %d fenced; "+
					"want none: a row the boot writes is above the stop, so its delivery would lift it", startRowIDs(starts), claims, worker, stop)
			}
			if got := stoppedStartRowOf(t, f.pool, worker); got != stop {
				t.Fatalf("the worker's stop row is %d after the boot, want %d", got, stop)
			}
		})
	}
}
