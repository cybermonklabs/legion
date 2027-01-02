package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/taskbranch"
)

// TaskLaunchBranches reads the branch recorded for each task launch of issue. A launch that is
// bound to a session or process without a branch started before the daemon recorded branches.
func (s *Store) TaskLaunchBranches(ctx context.Context, issue string) ([]taskbranch.Launch, error) {
	return ReadOnly(ctx, s.pool, "read the branches of a task's launches", func(ctx context.Context, tx pgx.Tx) ([]taskbranch.Launch, error) {
		return TaskLaunchBranchesIn(ctx, tx, issue)
	})
}

// TaskLaunchBranchesIn is TaskLaunchBranches inside the caller's transaction.
func TaskLaunchBranchesIn(ctx context.Context, tx pgx.Tx, issue string) ([]taskbranch.Launch, error) {
	rows, err := tx.Query(ctx, `select task_key, attempt::text, branch, branch is null and (session <> '' or process_generation > 0 or process_locator is not null)
		from task_agent_launches where issue = $1 order by task_key, attempt, launch`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskbranch.Launch, error) {
		var l taskbranch.Launch
		return l, row.Scan(&l.TaskKey, &l.Attempt, &l.Branch, &l.RanBefore)
	})
}

// RecordTaskLaunchBranch records the branch that the brief of a launch named. The first record
// stands, so a brief sent again names the branch the first one named. A launch that is bound
// already and has no branch belongs to a task that ran before the daemon recorded branches. It
// keeps none, so later briefs of its task still say so. A launch that took its process before its
// brief (BindTaskProcessBeforeBrief) gets its branch with that brief.
func (s *Store) RecordTaskLaunchBranch(ctx context.Context, saved SavedTaskLaunch, branch string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update task_agent_launches set branch = $5
			where issue = $1 and attempt = $2::uuid and launch = $3 and binding_id = $4::uuid
			  and session = '' and (branch is null and process_generation = 0 and process_locator is null
			    or branch = '' and prepared_task_brief is null)`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, branch)
		return err
	})
}
