package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestAStoredReadyOrFailureOfAClaimWhoseLastRunsTaskWasRemovedApplies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
		fact  func(key string) intake.Fact
		died  int
	}{
		{name: "the ready", state: "ready",
			fact: func(key string) intake.Fact {
				return intake.ClaimReady{Issue: key, Role: claim.RolePlanner, Launch: 2}
			}},
		{name: "the failure", state: "failed",
			fact: func(key string) intake.Fact {
				return intake.ClaimFailed{Issue: key, Role: claim.RolePlanner, Reason: "the launch budget ran out"}
			},
			died: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"planner", "implementer"}, agents: []claim.Agent{"planner", "implementer"}, state: record.TaskStopped, place: stepPlace(1)})
			planner := wakeTokenOf(t, root.Key, claim.RolePlanner)
			seedRun(t, pool, root.Key, root.Generation, "b", 1, planner, false)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().DeleteTasks(t.Context(), tx, root.Key, root.Generation, []string{"b"})
			})
			standAsRows(t, pool, root.Key)

			result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", fmt.Sprintf("supervise:%s:2:%s", planner, tc.state),
				tc.fact(root.Key), engine, admissionStub{})
			if err != nil || result.Refusal != nil {
				t.Fatalf("apply the planner's %s = %+v, %v; want it applied", tc.state, result.Refusal, err)
			}
			died := noticesOfKind(t, pool, root.Key, "worker-died")
			if len(died) != tc.died || (tc.died == 1 && (died[0].Role != claim.RolePlanner || strings.Contains(died[0].Reason, "task b"))) {
				t.Errorf("the worker-died notices after the planner's %s = %+v, want %d of the planner", tc.state, died, tc.died)
			}
		})
	}
}
