package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAFailedSettlementAtAnIntegrationTasksHeadWakesItsTester(t *testing.T) {
	t.Parallel()
	rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
		seedTasks(t, pool, "LEGION-208", wakeIssueGeneration,
			planTask{id: "f", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"f"}, state: record.TaskWaiting})
	})
	seedTaskBranch(t, rig.pool, "LEGION-208", "f", "legion/LEGION-208")
	seedTaskBranch(t, rig.pool, "LEGION-208", "d", "legion/LEGION-208.d")
	seedReleasedClaim(t, rig.pool, claim.RoleTester, "session-tester")

	rig.apply("settled", settlement("head1", "build"))

	start := oneWakeOf(t, rig.pool, "LEGION-208", claim.RoleTester, pods.WakeChecks, "head1", "build")
	t.Logf("the woken tester's task: %q", start.Task)
}
