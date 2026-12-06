package workflow

import (
	"context"
	"fmt"
	"slices"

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
// So the one task of a plan of one takes legion/<KEY> and queues no row. Its callers are the two
// starts of a task at its first step: the start of each ready task (startReady) and the start
// again of a stopped one (startAtFirstStep). A task the plan does not hold is refused, naming it
// (AssignTaskBranch).
//
// The plan it reads after the give is s's plan from then on, and s's walk takes the branch the
// plan's row of the task names (record.PlanTask.BranchOf), so the start's text names the task's
// working copy (standingPart) with no read of its own.
func (e *Engine) startTaskCopy(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	issue, task := s.issue, s.walk.taskID()
	branch, err := e.store.AssignTaskBranch(ctx, tx, issue.Key, issue.Generation, task.String())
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
	return e.enqueue(ctx, tx, issue.Key, record.TaskBranch{Generation: issue.Generation, Task: task.String()})
}

// nameStartBranch names start's branch where it is not the issue's own: the branch of the task
// the start is of, read from stored, or from the plan it loads where the producer read none. That
// task is the plan task the start names (record.SuperviseRequest.PlanTask), which every start the
// workflow writes for a step names, and a news-only start names for its holder's own step; and for
// a start that names none, the task record.ClaimTaskOf names for the start's claim from the start
// itself: the step of the entry it raised (record.SuperviseRequest.Entry) on the issue's phases
// rows, else, for a keyed agent's claim, the step its agent runs, else the role's one held task;
// else the plan's one task. One claim serves each role of an issue, and two tasks' steps of one role
// share it, so neither the claim's token nor its agent's name says which step a start is of. A start
// of which nothing names a task of the plan is refused, naming its claim (the role's own where the
// start names none) and its phase: its branch is unknown.
func nameStartBranch(ctx context.Context, tx pgx.Tx, store record.Store, key string, start *record.SuperviseRequest, stored *record.StoredPlan) error {
	if stored == nil {
		var err error
		stored, err = store.Plan(ctx, tx, key, start.Generation)
		if err != nil || stored == nil {
			return err
		}
	}
	own := claim.IssueBranch(key)
	if !slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return task.BranchOf(key) != own }) {
		return nil
	}
	id, named := record.TaskOf(start.PlanTask)
	token := start.Claim
	if !named {
		issue, err := store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue != nil {
			if token == "" {
				if token, err = stepClaim(*issue, key, start.Role); err != nil {
					return err
				}
			}
			var rows []record.PhaseRow
			if start.Entry > 0 {
				if rows, err = store.Phases(ctx, tx, key); err != nil {
					return err
				}
			}
			task, named := record.ClaimTaskOf(*issue, stored, rows, record.ClaimWork{Role: start.Role, Token: token, Entry: start.Entry})
			if !named {
				task, named = stored.OneTask()
			}
			if named {
				id = task
			}
		}
	}
	task, ok := stored.TaskOf(id)
	if !ok {
		return fmt.Errorf("the start of the %s of %s in %s: nothing names a step of the plan claim %s works (task %q); its branch is unknown",
			start.Role, key, start.Phase, token, id)
	}
	if branch := task.BranchOf(key); branch != own {
		start.Branch = branch
	}
	return nil
}
