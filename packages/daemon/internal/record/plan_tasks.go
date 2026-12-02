package record

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// AssignTaskBranch gives task of the plan of issue at generation its GitHub branch and answers it:
// the branch its row holds already, else the first name the generation has not given, in this
// order: the issue's own branch (claim.IssueBranch), then each give of the task's slug
// (claim.TaskBranchOfGive over plan.TaskSlug), legion/<issue>.<slug> first. GitHub keeps a branch
// and its commits after the task that held it was stopped and a later version removed it, so a
// name is given where the generation gave it (plan_branches, which neither DeleteTasks nor
// DeletePlan deletes) and where another task of the generation holds it (BranchOf): a task that a
// release before this one started works on the issue's own branch with no branch on its row, so
// the issue's branch counts as given while such a task stands. So two tasks never share one name,
// a task that starts after the first task to start was removed does not take the issue's branch,
// and a removed id that comes back takes a later give of its slug.
//
// One case is different, so that a plan of one task goes on on the issue's branch: where the plan
// holds this task alone and the generation gave each name it gave to the one task of a plan of one
// (plan_branches.one_task), the names the generation gave are not counted, and the task takes the
// issue's branch again. That is the one task a later version of a plan of one task gives in place
// of its stopped task, which goes on on the issue's branch and its pull request, as the task before
// it did. Once the generation gave a name to a task of a plan of several, no name is given twice in
// it, whatever its plan holds later.
//
// The name is written on the task's row and among the names the generation gave, with whether the
// plan held the task alone. The generation's task rows are locked first, so two transactions that
// start two tasks of the issue at one time give their names one after the other. A task the plan
// does not hold is refused, naming it.
func (s *Postgres) AssignTaskBranch(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (string, error) {
	describe := fmt.Sprintf("give task %s of %s at generation %d its branch", task, issue, generation)
	rows, err := tx.Query(ctx, `select task, branch, state from plan_tasks where issue = $1 and generation = $2
		order by task for update`, issue, int64(generation))
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	type taskRow struct {
		task, branch string
		state        TaskState
	}
	tasks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskRow, error) {
		var r taskRow
		return r, row.Scan(&r.task, &r.branch, &r.state)
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	given := map[string]bool{}
	held := false
	for _, r := range tasks {
		switch {
		case r.task == task && r.branch != "":
			return r.branch, nil
		case r.task == task:
			held = true
		case r.state != TaskWaiting || r.branch != "":
			given[PlanTask{Branch: r.branch}.BranchOf(issue)] = true
		}
	}
	if !held {
		return "", fmt.Errorf("%s: the plan holds no such task", describe)
	}
	names, err := tx.Query(ctx, `select branch, one_task from plan_branches where issue = $1 and generation = $2`, issue, int64(generation))
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	type nameRow struct {
		branch  string
		oneTask bool
	}
	gave, err := pgx.CollectRows(names, func(row pgx.CollectableRow) (nameRow, error) {
		var r nameRow
		return r, row.Scan(&r.branch, &r.oneTask)
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	alone := len(tasks) == 1
	if !alone || slices.ContainsFunc(gave, func(r nameRow) bool { return !r.oneTask }) {
		for _, r := range gave {
			given[r.branch] = true
		}
	}
	branch, slug := claim.IssueBranch(issue), plan.TaskSlug(task)
	for give := 1; given[branch]; give++ {
		branch = claim.TaskBranchOfGive(issue, slug, give)
	}
	// The one name the generation can give again is the issue's branch, to the task a plan of one
	// holds alone, so that name keeps its first row.
	if _, err := tx.Exec(ctx, `insert into plan_branches (issue, generation, branch, one_task) values ($1, $2, $3, $4)
		on conflict (issue, generation, branch) do nothing`, issue, int64(generation), branch, alone); err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	if _, err := tx.Exec(ctx, `update plan_tasks set branch = $4 where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task, branch); err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return branch, nil
}

// SetJoinConflicts writes needs as the needs of task of the plan of issue at generation whose merge
// into the task's branch GitHub refused as a conflict, in place of what the row held: each
// task_branch row of the task joins its needs again, so the newest join is the one its first step
// repairs. A task the plan does not hold is refused, naming it.
func (s *Postgres) SetJoinConflicts(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, needs []string) error {
	describe := fmt.Sprintf("write the needs whose join conflicted of task %s of %s at generation %d", task, issue, generation)
	if needs == nil {
		needs = []string{}
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set join_conflicts = $4 where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task, needs)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task", describe)
	}
	noteRecordWrite(ctx)
	return nil
}
