package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// MarkTaskLaunchSettled records whether the task of a launch that has not ended is settled. A launch that ended
// since it was read keeps its mark: nobody asks a launch without a process what it works on.
func (s *Store) MarkTaskLaunchSettled(ctx context.Context, saved SavedTaskLaunch, settled bool) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update task_agent_launches set settled = $5
			where issue = $1 and attempt = $2::uuid and launch = $3 and binding_id = $4::uuid and ended_at is null`,
			saved.Issue, saved.Attempt, saved.Launch, saved.BindingID, settled)
		return err
	})
}
