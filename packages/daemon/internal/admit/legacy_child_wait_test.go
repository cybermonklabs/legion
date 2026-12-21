package admit

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAdmissionReturnsOnlyTheLegacyOwnerPlanChildWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	a := quiet(t, 2)
	const owner, defaulted = "LEGION-820", "LEGION-821"
	const task = "Continue the saved review of LEGION-820. Issue: LEGION-820. Phase: reviewing."
	version, tasks, steps := ownersPlanRows(t, owner, owner, 1, record.PlanTask{State: record.TaskWaiting})
	steps[1].Position = 3
	steps = append(steps, record.PlanStep{Issue: owner, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing"})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPlan(context.Background(), tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			t.Fatal(err)
		}
	})
	spWaiting(t, pool, owner, phase.Reviewing, task, "unbound child was open", nil)
	spWaiting(t, pool, defaulted, phase.Reviewing, "Review default work.", "unbound child is open", nil)
	seedPullRequest(t, pool, owner, 42, record.PullRequestOpen)
	seedMirrorChild(t, pool, "LEGION-822", "backlog", owner)
	seedMirrorChild(t, pool, "LEGION-823", "backlog", defaulted)
	before := issue(t, pool, defaulted).ChildrenWait
	if before == nil || issue(t, pool, owner).ChildrenWait == nil {
		t.Fatal("the old release fixture did not store both waits")
	}
	spPass(t, pool, a)
	spPass(t, pool, a)
	got := issue(t, pool, owner)
	if got.Phase != phase.Reviewing || got.ChildrenWait != nil || got.Generation != 1 {
		t.Fatalf("the owner plan after two passes = %s, wait %v, generation %d; want the saved review at generation 1, once", got.Phase, got.ChildrenWait, got.Generation)
	}
	var starts []record.SuperviseRequest
	for _, row := range pwPayloads[record.SuperviseRequest](t, pool, owner) {
		if row.Op == "start" && (row.Role == claim.RoleReviewer || row.Role == claim.RoleTester) {
			starts = append(starts, row)
		}
	}
	if len(starts) != 1 || starts[0].Role != claim.RoleReviewer || !strings.Contains(starts[0].Task, task) {
		t.Fatalf("owner plan starts = %+v, want the saved review and no return to testing", starts)
	}
	held := issue(t, pool, defaulted)
	if held.Phase != phase.AwaitingChildren || held.ChildrenWait == nil || held.ChildrenWait.Owner != before.Owner || held.ChildrenWait.Task != before.Task {
		t.Fatalf("default task after two passes = %s, wait %+v, want the same held review", held.Phase, held.ChildrenWait)
	}
}
