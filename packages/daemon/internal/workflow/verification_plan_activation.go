package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// queueVerificationBranchesRead queues the read of the issue's newest person-approved Verification
// version (record.VerificationBranchesRead) when tasks, the plan coming into force, hold a task that
// does not merge by itself and did not stand so in earlier, the plan in force before it (nil for
// none), for tellNonMergingBranches to judge. A version that makes no task stop merging by itself
// brings no branch under judgment that the earlier plan's own read did not.
func (e *Engine) queueVerificationBranchesRead(ctx context.Context, tx pgx.Tx, issue string, tasks []plan.Task, earlier *record.StoredPlan) error {
	added := nonMergingTasks(tasks)
	if earlier != nil {
		before := nonMergingTasks(earlier.Blocks())
		added = slices.DeleteFunc(added, func(id string) bool { return slices.Contains(before, id) })
	}
	if len(added) == 0 {
		return nil
	}
	// Approval preparation and plan registration can each read before the other's write commits.
	return e.enqueue(ctx, tx, issue, record.VerificationBranchesRead{})
}

// nonMergingTasks is the id of each of tasks that does not merge by itself (plan.Merging).
func nonMergingTasks(tasks []plan.Task) []string {
	merging := plan.Merging(tasks)
	var ids []string
	for _, task := range tasks {
		if _, merges := slices.BinarySearch(merging, task.ID); !merges {
			ids = append(ids, task.ID)
		}
	}
	return ids
}
