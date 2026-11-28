package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// startTaskCopy gives task, a task of issue's plan at its generation as the caller read it, its
// branch at its start, in the transaction that starts it (record.Store.AssignTaskBranch: once, the
// issue's own branch for the first task of the generation to start, else the first give of the
// task's slug the generation gave no task). A task whose branch is not the issue's own, or that
// needs other tasks, gets one task_branch row (record.TaskBranch), which makes its branch on GitHub
// at the work of its needs; no start waits for that row. The task that holds the issue's own branch
// and needs none queues nothing: the issue_branch row its first step queues makes that branch
// (gateOpened). So the one task of a plan of one, which each plan this release takes is, takes
// legion/<KEY> and queues no row, as every task did before tasks had branches of their own. A task
// the plan does not hold is refused, naming it (AssignTaskBranch).
func (e *Engine) startTaskCopy(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.PlanTask) error {
	branch, err := e.store.AssignTaskBranch(ctx, tx, issue.Key, issue.Generation, task.Task)
	if err != nil {
		return err
	}
	if branch == claim.IssueBranch(issue.Key) && len(task.Needs) == 0 {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.TaskBranch{Generation: issue.Generation, Task: task.Task})
}
