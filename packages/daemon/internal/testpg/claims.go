package testpg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ClaimSnapshot reads all the fixture's claims, including ended trees, for test assertions.
// Production reads use the indexed store surfaces instead.
func ClaimSnapshot(ctx context.Context, st *store.Store, project string) ([]supervise.Claim, error) {
	return store.ReadOnly(ctx, st.Pool(), "read the test fixture's claims", func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return ClaimSnapshotTx(ctx, st, tx, project)
	})
}

// ClaimSnapshotTx reads the fixture's issue keys and then its claims in the caller's transaction.
func ClaimSnapshotTx(ctx context.Context, st *store.Store, tx pgx.Tx, project string) ([]supervise.Claim, error) {
	rows, err := tx.Query(ctx, `select distinct issue from claims where project = $1`, project)
	if err != nil {
		return nil, fmt.Errorf("read test claim issues: %w", err)
	}
	var issues []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			rows.Close()
			return nil, err
		}
		issues = append(issues, issue)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return st.IssuesClaimsTx(ctx, tx, project, issues)
}
