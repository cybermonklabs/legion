package store

import (
	"context"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// widenVersions shares the identity-column ALTER, where needed, without changing
// any recorded id, identity, applied text or application time. The previous broker
// reads applied_at (not version) on serving paths and accepts unknown versions in
// pgmigrate.Reconcile, so it can still boot and serve over this expanded table.
func widenVersions(columns map[string]string) []string {
	if columns["version"] == "integer" {
		return []string{"alter column version type bigint"}
	}
	return nil
}

// migrateTransactional applies the pending transactional prefix atomically and
// returns the first pending non-transactional file. The initial ALTER commits in
// its own short transaction, as in the previous runner, so its ACCESS EXCLUSIVE
// lock is gone before any pending migration runs. Both transactions use the
// previous release's transaction-level advisory key, never a session-level one.
func (s *Store) migrateTransactional(ctx context.Context, migrations []pgmigrate.Migration) (*pgmigrate.Migration, error) {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseMigrationConn(ctx, conn)
	beforeConnect := s.Pool.Config().BeforeConnect
	if err := s.locking.RetryVersionTableLockTimeouts(ctx, versionTable, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := lockAndPin(ctx, s.locking, tx); err != nil {
				return err
			}
			return pgmigrate.EnsureIdentityColumns(ctx, tx, versionTable, widenVersions)
		})
	}); err != nil {
		return nil, err
	}
	var fixes []pgmigrate.Fix
	var pending *pgmigrate.Migration
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := lockAndPin(ctx, s.locking, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `create table if not exists broker_schema_migrations (version bigint primary key, applied_at timestamptz not null default now(), `+pgmigrate.IdentityColumns+`)`); err != nil {
			return fmt.Errorf("create broker_schema_migrations: %w", err)
		}
		// An old boot can create its integer table between these two transactions.
		if err := pgmigrate.EnsureIdentityColumns(ctx, tx, versionTable, widenVersions); err != nil {
			return err
		}
		recorded, reconciled, err := pgmigrate.ReconcileRecorded(ctx, tx, versionTable, migrations)
		if err != nil {
			return pgmigrate.Labelled(versionTable, err)
		}
		fixes = reconciled
		applied := make(map[int]bool, len(recorded))
		for _, row := range recorded {
			applied[row.Version] = true
		}
		for i := range migrations {
			migration := &migrations[i]
			if applied[migration.Version] {
				continue
			}
			if migration.NonTransactional {
				pending = migration
				break
			}
			if err := s.locking.Exec(ctx, tx, *migration, beforeConnect); err != nil {
				return err
			}
			if err := pgmigrate.Record(ctx, tx, versionTable, *migration); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return pending, nil
}

func (s *Store) migrateAll(ctx context.Context, fsys fs.FS) error {
	migrations, err := pgmigrate.LoadBuilt(fsys, "migrations")
	if err != nil {
		return fmt.Errorf("migrations refused, none applied: %w", err)
	}
	var runner *pgx.Conn
	defer func() {
		if runner != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
			defer cancel()
			_ = runner.Close(cleanup)
		}
	}()
	for {
		pending, err := s.migrateTransactional(ctx, migrations)
		if err != nil || pending == nil {
			return err
		}
		if runner == nil {
			runner, err = s.migrationRunnerConnection(ctx)
			if err != nil {
				return err
			}
		}
		if err := s.locking.RetryLockTimeouts(ctx, pending.Name, func(ctx context.Context) error {
			return s.applyNonTransactional(ctx, runner, migrations, *pending)
		}); err != nil {
			return err
		}
	}
}

// migrationRunnerConnection owns the idle session used through the last build and
// version record. This is the integration seam for the registry's named session
// lock class "migration-runner": take that class here with client-side try-lock
// polling before returning the connection. The registry does not exist yet, so
// explicit runs are NOT serialized; operators must run only one at a time.
// No substitute key or no-op lock implementation is installed here. Closing this
// hijacked session ends its lifetime even after cancellation or failed cleanup.
func (s *Store) migrationRunnerConnection(ctx context.Context) (*pgx.Conn, error) {
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	if err := pgmigrate.ResetSession(ctx, pooled.Conn()); err != nil {
		releaseMigrationConn(ctx, pooled)
		return nil, fmt.Errorf("reset the migration runner connection: %w", err)
	}
	return pooled.Hijack(), nil
}

// applyNonTransactional takes the boot-compatible key only around the pre-build
// check and the final recheck/record. ExecNonTransactional runs between those
// transactions on an idle connection: no 8330001 lock or open snapshot survives
// across the build. A failed build records nothing; pgmigrate removes its INVALID
// index before the next attempt.
func (s *Store) applyNonTransactional(ctx context.Context, conn *pgx.Conn, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	applied, err := s.recordNonTransactional(ctx, conn, migrations, migration, false)
	if err != nil || applied {
		return err
	}
	if err := s.locking.ExecNonTransactional(ctx, conn, migration, s.Pool.Config().BeforeConnect); err != nil {
		return err
	}
	_, err = s.recordNonTransactional(ctx, conn, migrations, migration, true)
	return err
}

func (s *Store) recordNonTransactional(ctx context.Context, conn *pgx.Conn, migrations []pgmigrate.Migration, migration pgmigrate.Migration, record bool) (bool, error) {
	var applied bool
	var fixes []pgmigrate.Fix
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := lockAndPin(ctx, s.locking, tx); err != nil {
			return err
		}
		var err error
		applied, fixes, err = pgmigrate.RecheckRecorded(ctx, tx, versionTable, migrations, migration)
		if err != nil || applied || !record {
			return err
		}
		return pgmigrate.Record(ctx, tx, versionTable, migration)
	})
	if err == nil {
		pgmigrate.LogFixes(versionTable, fixes)
	}
	return applied, err
}
