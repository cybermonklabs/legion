package store

// LEAD'S TEMPORARY STUB FOR W3 ONLY. W1 writes the real file; never commit this one.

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
	return UpgradePrecheckFailure(PrecheckErrorQuery)
}

func RecheckUpgradeVersion(ctx context.Context, tx UpgradeRecheckTx, project string, version int64) UpgradePrecheck {
	return UpgradePrecheckFailure(PrecheckErrorQuery)
}

func UpgradeGuardedVersions() []int64 {
	return []int64{20261218200127, 20261223231252, 20261225235258, 20261225235259, 20261225235300, 20261225235301}
}

func UpgradeCheckVersions(check string) []int64 {
	switch check {
	case CheckLegacyAgentWaits:
		return []int64{20261218200127}
	case CheckObsoleteHolds:
		return []int64{20261223231252}
	case CheckSuspensionPreservation:
		return []int64{20261225235258, 20261225235259, 20261225235300, 20261225235301}
	}
	return nil
}

func UpgradePrecheckErrorCode(err error, fallback string) string { return fallback }
