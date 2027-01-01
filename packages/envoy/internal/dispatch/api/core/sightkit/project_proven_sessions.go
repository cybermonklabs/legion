package sightkit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ProvenSessionsLock is the lock of project's setting for proven sessions.
func ProvenSessionsLock(project string) store.AdvisoryLock {
	return store.AdvisoryLock{Key: `hashtext('dispatch-proven-sessions'), hashtext($1)`, Arg: project}
}

func lockProvenSessionsShared(ctx context.Context, tx pgx.Tx, project string) error {
	if err := store.LockAdvisoryShared(ctx, tx, ProvenSessionsLock(project)); err != nil {
		return fmt.Errorf("lock the proven-sessions setting of %s for share: %w", project, err)
	}
	return nil
}

func ReadProvenSessionsShared(ctx context.Context, tx pgx.Tx, project string) (bool, error) {
	if err := lockProvenSessionsShared(ctx, tx, project); err != nil {
		return false, err
	}
	return ReadProvenSessions(ctx, tx, project)
}

func ReadProvenSessions(ctx context.Context, q wirekit.Queryer, project string) (bool, error) {
	var on bool
	if err := q.QueryRow(ctx, `select proven_sessions from projects where key = $1`, project).Scan(&on); err != nil {
		return false, fmt.Errorf("read the proven-sessions setting of %s: %w", project, err)
	}
	return on, nil
}
