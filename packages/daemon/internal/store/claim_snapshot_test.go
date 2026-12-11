package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// These test-only snapshots retain the historical whole-project baseline for fixture assertions.
func (s *Store) EveryClaimOfProject(ctx context.Context, project string) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read the test fixture's claims", func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return s.EveryClaimOfProjectTx(ctx, tx, project)
	})
}

func (s *Store) EveryClaimOfProjectTx(ctx context.Context, tx pgx.Tx, project string) ([]supervise.Claim, error) {
	return readClaims(ctx, tx, " where c.project = $1", project)
}
