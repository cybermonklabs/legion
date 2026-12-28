package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func seedAt(t *testing.T, pool *pgxpool.Pool, issue record.Issue, at phase.Phase) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		seeded, err := recordtest.SeedAt(t.Context(), tx, record.NewStore(), issue, at)
		if err != nil {
			return err
		}
		return standsAsSeeded(t.Context(), tx, seeded)
	})
}

func standsAsSeeded(ctx context.Context, tx pgx.Tx, seeded record.Issue) error {
	stored, err := record.NewStore().Plan(ctx, tx, seeded.Key, seeded.Generation)
	if err != nil {
		return err
	}
	at, hold := derivedStanding(seeded, walksOf(seeded.Key, stored))
	if at != seeded.Phase || (hold == nil) != (seeded.Hold == nil) || hold != nil && (hold.From != seeded.Hold.From || hold.Reason != seeded.Hold.Reason) {
		return fmt.Errorf("seed %s at %s, hold %+v: its rows put it at %s, hold %+v", seeded.Key, seeded.Phase, seeded.Hold, at, hold)
	}
	return nil
}

func standAsRows(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("stand %s where its rows put it: %v", key, err)
		}
		stored, err := records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		at, hold := derivedStanding(*issue, walksOf(key, stored))
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: at, Hold: hold})
	})
}
