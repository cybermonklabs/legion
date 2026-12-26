package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// RetireAtBoot drops obsolete work and records before the outbox starts. The boot holds only
// its own project lock, so other projects must keep the work their older daemons still use.
func (s *Store) RetireAtBoot(ctx context.Context, project string) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	err := TransactScoped(ctx, s.pool, "retire obsolete work", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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
		if _, err := tx.Exec(ctx, `delete from outbox where project = $1
			and (kind = 'issue_suspend' or kind = 'supervise' and payload->>'op' = 'end_session')
			and (payload ? 'turnStart' or payload ? 'podUid')`, project); err != nil {
			return err
		}
		token, err := claim.ProjectToken(project)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `delete from pod_holds where project = $1`, token)
		return err
	})
	if err != nil {
		return fmt.Errorf("retire %s's obsolete work at boot: %w", project, err)
	}
	return nil
}
