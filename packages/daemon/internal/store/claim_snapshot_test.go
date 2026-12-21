package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// projectClaimsForTest is every claim of project in token order, the whole-project read the
// daemon no longer makes, kept for this package's fixture assertions alone.
func (s *Store) projectClaimsForTest(ctx context.Context, project string) ([]supervise.Claim, error) {
	return ReadOnly(ctx, s.pool, "read the test fixture's claims", func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return projectClaimsTxForTest(ctx, tx, project)
	})
}

// projectClaimsTxForTest is projectClaimsForTest in the caller's transaction.
func projectClaimsTxForTest(ctx context.Context, tx pgx.Tx, project string) ([]supervise.Claim, error) {
	return readClaims(ctx, tx, " where c.project = $1", project)
}
