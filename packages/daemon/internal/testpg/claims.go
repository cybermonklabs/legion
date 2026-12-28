package testpg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func ClaimSnapshot(ctx context.Context, st *store.Store, project string) ([]supervise.Claim, error) {
	return store.ReadOnly(ctx, st.Pool(), "read the test fixture's claims", func(ctx context.Context, tx pgx.Tx) ([]supervise.Claim, error) {
		return ClaimSnapshotTx(ctx, st, tx, project)
	})
}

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
