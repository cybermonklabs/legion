package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// RetireObsoleteOutboxAtBoot drops obsolete work before the outbox starts. The boot holds only
// its own project lock, so other projects must keep the work their older daemons still use.
func (s *Store) RetireObsoleteOutboxAtBoot(ctx context.Context, project string) (int64, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return 0, err
	}
	var settled int64
	err := TransactScoped(ctx, s.pool, "retire obsolete outbox work", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `with retired as (
			delete from outbox where project = $1 and kind = 'merge_forward'
		), cleared as (
			update pull_requests as pr set merge_forward = null
			from issues as i
			where i.key = pr.issue and i.project = $1 and pr.merge_forward is not null
		)
		update outbox set payload = payload - 'mergeForward'
		where project = $1 and kind = 'phase_ended' and jsonb_typeof(payload) = 'object' and payload ? 'mergeForward'`, project); err != nil {
			return err
		}
		notices, err := tx.Exec(ctx, `delete from outbox where project = $1 and kind = 'controller_notice'
			and payload->>'kind' in ('architect-escalation', 'stall-stopped')`, project)
		settled = notices.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("retire %s's obsolete outbox work at boot: %w", project, err)
	}
	return settled, nil
}
