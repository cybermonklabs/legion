package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A check-state event can decide every testing task, even when the issue's derived phase names a
// different task or its first testing task has not completed. The read before the transaction
// must therefore read the agents and fence against changes to every completed testing task, the
// second of two completed ones among them: a change to b's completion after the read is refused
// as stale whether a has completed or not.
func TestAStateEventReadsEveryCompletedTestingTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		phase      phase.Phase
		first      int
		aCompleted bool
	}{
		{"the issue stands in implementing while b tests", phase.Implementing, 1, false},
		{"the first testing task has not completed", phase.Testing, 2, false},
		{"both testing tasks have completed", phase.Testing, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := stepRoot(t, pool, tc.phase)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"implementer", "tester", "reviewer"}, state: record.TaskRunning, place: stepPlace(tc.first)},
				planTask{id: "b", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"implementer-2", "tester-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)})
			seedArchitectClaim(t, pool, root.Key)
			if tc.aCompleted {
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: "test-a", StepTask: "a", StepPlace: 2, Entry: 1,
					HandoffCommit: headOne, HandoffRecord: "test-a", HandoffVersion: 1, StatesSerial: new(int64(1))})
			}
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: "test-b", StepTask: "b", StepPlace: 2, Entry: 1,
				HandoffCommit: headTwo, HandoffRecord: "test-b", HandoffVersion: 1, StatesSerial: new(int64(1))})
			engine := returnEngine()
			reads := 0
			engine.cfg.ReadTotals = func(_ context.Context, _ []claim.Token) (FactReads, FactPendingFinals) { reads++; return nil, nil }
			fact := intake.DispatchCheckState{Key: root.Key, Serial: 1, Repo: statesRepo, Head: headTwo,
				Check: "k1", State: "yes", Checks: []string{"k1"}}
			read := engine.ReadFact(t.Context(), pool, fact)
			if reads != 1 {
				t.Fatalf("the event read agent totals %d times, want once for the completed testing steps", reads)
			}
			// Change b's completion after the read. Applying on that read would charge a different
			// completion, so the guard must refuse it as stale.
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: "test-b", StepTask: "b", StepPlace: 2, Entry: 2,
				HandoffCommit: headTwo, HandoffRecord: "test-b-new", HandoffVersion: 2, StatesSerial: new(int64(1))})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				if err := engine.staleTestingRead(read, tx, root.Key); !errors.Is(err, intake.ErrStaleRead) {
					t.Fatalf("the transaction after b's completion changed = %v, want ErrStaleRead", err)
				}
				return nil
			})
		})
	}
}
