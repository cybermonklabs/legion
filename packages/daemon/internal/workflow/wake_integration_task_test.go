package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A failed settlement on the issue's branch tells the architect and the tester of the task
// that owns the branch. The downstream implementer is not told, and the settlement does not
// start the tester's queued claim.
func TestAFailedSettlementAtAnIntegrationTasksHeadTellsItsTester(t *testing.T) {
	t.Parallel()
	rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
		seedTasks(t, pool, "LEGION-208", wakeIssueGeneration,
			planTask{id: "f", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"f"}, state: record.TaskWaiting})
	})
	seedTaskBranch(t, rig.pool, "LEGION-208", "f", "legion/LEGION-208")
	seedTaskBranch(t, rig.pool, "LEGION-208", "d", "legion/LEGION-208.d")
	seedWakeClaimOf(t, rig.pool, "LEGION-208", claim.RoleTester, "session-tester", 0)

	rig.apply("settled", settlement("head1", "build"))

	body := toldBody(`CI settled at head1: "build" failed`)
	assertRoleMessages(t, rig.pool, "LEGION-208", []record.RoleMessage{
		{Role: roleToken(t, claim.RoleArchitect), Body: body},
		{Role: roleToken(t, claim.RoleTester), Body: body},
	})
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none from the settlement", starts)
	}
}
