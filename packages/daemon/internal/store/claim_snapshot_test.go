package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func (s *Store) projectClaimsForTest(ctx context.Context, project string) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read the test fixture's claims", func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return projectClaimsTxForTest(ctx, tx, project)
	})
}

func projectClaimsTxForTest(ctx context.Context, tx pgx.Tx, project string) ([]supervise.Claim, error) {
	return readClaims(ctx, tx, " where c.project = $1", project)
}
