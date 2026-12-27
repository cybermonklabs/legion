package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// LossyUpgradeError refuses a store that a lossy migration has not reached and that no conversion
// repaired: this build would run that migration's statements with nothing captured.
type LossyUpgradeError struct {
	Pending []int
}

func (e *LossyUpgradeError) Error() string {
	return fmt.Sprintf("the store has lossy migrations pending (%v) and no converted or native upgrade cutover: this build does not convert a store, so it writes nothing to it", e.Pending)
}

// RefuseLossyUpgrade reads, in one read-only transaction, whether the store has a lossy migration
// pending with no converted or native upgrade_cutover row, and returns a *LossyUpgradeError if so.
// An empty store, which the migrations bootstrap, passes.
func (s *Store) RefuseLossyUpgrade(ctx context.Context) error {
	ctx = pg.InClass(ctx, pg.ClassBoot)
	return TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		exists, err := pg.SchemaVersionExists(ctx, tx)
		if err != nil || !exists {
			return err
		}
		var recorded []int
		if err := tx.QueryRow(ctx, `select coalesce(array_agg(version::bigint), '{}') from schema_version where version = any($1::bigint[])`,
			migrations.LossyVersions).Scan(&recorded); err != nil {
			return fmt.Errorf("read the lossy migrations schema_version records: %w", err)
		}
		pending := slices.DeleteFunc(slices.Clone(migrations.LossyVersions), func(v int) bool { return slices.Contains(recorded, v) })
		if len(pending) == 0 {
			return nil
		}
		var repaired bool
		if err := tx.QueryRow(ctx, `select to_regclass('upgrade_cutover') is not null`).Scan(&repaired); err != nil {
			return fmt.Errorf("read whether the store has an upgrade cutover: %w", err)
		}
		if repaired {
			if err := tx.QueryRow(ctx, `select exists (select 1 from upgrade_cutover where state in ('converted', 'native'))`).Scan(&repaired); err != nil {
				return fmt.Errorf("read the upgrade cutover: %w", err)
			}
		}
		if repaired {
			return nil
		}
		return &LossyUpgradeError{Pending: pending}
	})
}
