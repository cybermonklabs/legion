package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

// RetireMergeForwardAtBoot drops obsolete work before the outbox starts. The boot holds only
// its own project lock, so other projects must keep the work their older daemons still use.
func (s *Store) RetireMergeForwardAtBoot(ctx context.Context, project string) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	err := TransactScoped(ctx, s.pool, "retire base-merge requests", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with retired as (
			delete from outbox where project = $1 and kind = 'merge_forward'
		), cleared as (
			update pull_requests as pr set merge_forward = null
			from issues as i
			where i.key = pr.issue and i.project = $1 and pr.merge_forward is not null
		)
		update outbox set payload = payload - 'mergeForward'
		where project = $1 and kind = 'phase_ended' and jsonb_typeof(payload) = 'object' and payload ? 'mergeForward'`, project)
		return err
	})
	if err != nil {
		return fmt.Errorf("retire %s's base-merge requests at boot: %w", project, err)
	}
	return nil
}
