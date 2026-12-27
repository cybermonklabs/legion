package store

// LEAD'S TEMPORARY STUB FOR W2 ONLY. W1 writes the real file; never commit this one.

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type UpgradePrecheckReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type UpgradeRecheckTx interface {
	UpgradePrecheckReader
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func PrecheckUpgrade(ctx context.Context, q UpgradePrecheckReader, project string) UpgradePrecheck {
	var one int
	if err := q.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		return UpgradePrecheckFailure(UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
	}
	return UpgradePrecheckFailure(PrecheckErrorQuery)
}

func UpgradePrecheckErrorCode(err error, fallback string) string { return fallback }
