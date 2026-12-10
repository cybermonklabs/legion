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

// nameStartBranch reads the task named by the start producer from stored, or
// loads the plan when the producer has no scope. A start with no task ID
// (including a news-only start) selects the task of its worker's run (startRun),
// where that run is of the start's role and runs a step of its phase. A start
// whose worker runs no such run selects none.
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
	id := start.PlanTask
	token := start.Claim
	if id == "" {
		issue, err := store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue != nil {
			run, ran, err := startRun(ctx, tx, store, *issue, *start)
			if err != nil {
				return err
			}
			if ran {
				id, token = run.Ref.Task().String(), run.Claim
			}
		}
	}
	task, ok := stored.TaskOf(id)
	if !ok {
		if token == "" {
			// A start that names no claim runs under its role's own token
			// (record.SuperviseRequest.ClaimOf), so that is the claim the refusal names.
			if project, err := claim.ProjectToken(claim.ProjectOfKey(key)); err == nil {
				token, _ = start.ClaimOf(project, key)
			}
		}
		return fmt.Errorf("the start of the %s of %s in %s: claim %s runs no step of the plan (task %q); its branch is unknown",
			start.Role, key, start.Phase, token, id)
	}
	if branch := task.BranchOf(key); branch != own {
		start.Branch = branch
	}
	return nil
}

// startRun is the run a start of start.Role in start.Phase that names no task works, and true: the
// run of issue its claim runs (record.Store.RunOfClaim: its open run, else its latest run at the
// issue's generation), and for a start that names no claim, the open run the role works
// (record.RunOfRole), the claim of the role's worker; in either case only where that run is the
// role's (record.Run.Role) and runs a step of the start's phase, its running step at the run's place
// (record.Issue.Running). It is false where none is: a role that works no run now, whose start
// names no task of the plan.
func startRun(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, start record.SuperviseRequest) (record.Run, bool, error) {
	var run record.Run
	if start.Claim != "" {
		selected, ran, err := claimRun(ctx, store, tx, issue, start.Claim)
		if err != nil || !ran {
			return record.Run{}, false, err
		}
		if selected.Role != start.Role {
			return record.Run{}, false, nil
		}
		run = selected
	} else {
		runs, err := store.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return record.Run{}, false, err
		}
		selected, ran := record.RunOfRole(runs, issue.Key, start.Role)
		if !ran {
			return record.Run{}, false, nil
		}
		run = selected
	}
	for _, step := range issue.Running {
		if step.Place.StepPlace(step.Task) == run.Ref.Place() && step.Phase == start.Phase {
			return run, true, nil
		}
	}
	return record.Run{}, false, nil
}
