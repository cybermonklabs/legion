package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// startTaskCopy gives s's task its branch at a start of the task at its first step, in the
// transaction that starts it (record.Store.AssignTaskBranch: once, the issue's own branch for the
// first task of the generation to start, else the first give of the task's slug the generation gave
// no task, and the issue's own branch again for the one task a later version of a plan of one gives
// in place of its stopped task). A task whose branch is not the issue's own, or that needs other
// tasks, gets one task_branch row (record.TaskBranch), which makes its branch on GitHub at the work
// of its needs; no start waits for that row. The task that holds the issue's own branch and needs
// none queues nothing: the issue_branch row its first step queues makes that branch (gateOpened).
// So the one task of a plan of one takes legion/<KEY> and queues no row, as every task did before
// tasks had branches of their own. Its callers are the two starts of a task at its first step: the
// start of each ready task (startReady) and the start again of a stopped one (startAtFirstStep). A
// task the plan does not hold is refused, naming it (AssignTaskBranch).
//
// The plan it reads after the give is s's plan from then on, and s's walk takes the branch the
// plan's row of the task names (record.PlanTask.BranchOf), so the start's text names the task's
// working copy (standingPart) with no read of its own.
func (e *Engine) startTaskCopy(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	issue, task := s.issue, s.walk.Task
	branch, err := e.store.AssignTaskBranch(ctx, tx, issue.Key, issue.Generation, task)
	if err != nil {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	// AssignTaskBranch refused a task the plan does not hold, in this transaction, so a plan read
	// after it that holds no such task is an error.
	row, ok := stored.TaskOf(task)
	if !ok {
		return fmt.Errorf("start the copy of task %s of %s: its plan holds no such task", task, issue.Key)
	}
	s.plan, s.walk.Branch = stored, row.BranchOf(issue.Key)
	if branch == claim.IssueBranch(issue.Key) && len(row.Needs) == 0 {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.TaskBranch{Generation: issue.Generation, Task: task})
}
