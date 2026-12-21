package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An issue at generation 2, with no next change open, runs its plan of one default task from its
// start, while generation 1 gave legion/<KEY>. The issue_branch row writes that branch at each
// generation's start, so default starts at once on it and queues no task_branch row.
//
// The fault it catches is a default task that takes generation 1's give as a reuse of its ref and
// waits for a join that meets the issue's own open pull request or unmerged commits (its control:
// TestDefaultTaskWithoutNeedsStartsAtOnceOnTheIssuesBranch, the same start in one generation).
func TestADefaultTaskOfALaterGenerationStartsAtOnceOnTheIssuesBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRootAt(t, pool, "LEGION-208", phase.Admitted, 2)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	execSQL(t, pool, `insert into plan_branches (issue, generation, branch) values ($1, 1, $2)`, root.Key, claim.IssueBranch(root.Key))
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "default", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})

	firstStepRaw(t, pool, engine, root.Key)

	if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
		t.Errorf("the task_branch rows of %s = %v, want none", root.Key, rows)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Errorf("the implementer's starts of %s = %+v, want one", root.Key, starts)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	if branch := tasks["default"].BranchOf(root.Key); branch != claim.IssueBranch(root.Key) {
		t.Errorf("default works on %s, want %s", branch, claim.IssueBranch(root.Key))
	}
	assertWaits(t, tasks, "default", stepPlace(1), record.StepWaitNone)
}
