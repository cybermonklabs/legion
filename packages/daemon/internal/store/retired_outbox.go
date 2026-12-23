package store

import (
	"context"
	"fmt"
)

// RetireMergeForwardAtBoot drops obsolete work before the outbox starts. The boot holds only
// its own project lock, so other projects must keep the work their older daemons still use.
func (s *Store) RetireMergeForwardAtBoot(ctx context.Context, project string) error {
	_, err := s.pool.Exec(ctx, `with retired as (
		delete from outbox where project = $1 and kind = 'merge_forward'
	)
	update outbox set payload = payload - 'mergeForward'
	where project = $1 and kind = 'phase_ended' and jsonb_typeof(payload) = 'object' and payload ? 'mergeForward'`, project)
	if err != nil {
		return fmt.Errorf("retire %s's queued base-merge requests at boot: %w", project, err)
	}
	return nil
}
