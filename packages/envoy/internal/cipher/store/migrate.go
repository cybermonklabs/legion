package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/clock"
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
// It is the serving boot's run: both transactions run on a connection it takes from
// the pool for itself, under one Locking for the run (pgmigrate.Locking.ForRun).
func (s *Store) migrateTransactional(ctx context.Context, migrations []pgmigrate.Migration) (*pgmigrate.Migration, error) {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseMigrationConn(ctx, conn)
	return s.migrateTransactionalOn(ctx, s.locking.ForRun(), conn.Conn(), migrations)
}

// migrateTransactionalOn also serves the explicit runner, which already owns
// its one connection. It must not borrow a second slot from a size-one pool.
//
// run is the caller's Locking for its run (pgmigrate.Locking.ForRun), which every lock wait of
// both transactions runs under (lockAndPin, Exec). A lock wait of the first transaction that
// outlasts its bound rolls that transaction back and tries it again after a pause on the
// Locking's Clock (Locking.RetryVersionTableLockTimeouts), so a boot that starts while a pg_dump
// holds the table waits it out, within the run's RetryBudget (pgmigrate.LockTimeoutRetryBudget,
// three minutes, in production), which its timed-out attempts and the pauses between them spend,
// rather than fail on its first wait. Where a pause of that retry wakes past the end of the
// budget, the retry returns its last lock timeout and makes no further attempt, so the run fails
// before the second transaction begins and the next start applies the migrations; an attempt of
// the first that succeeds spends none of the budget, however long it waited.
//
// The run's Locking gives the second transaction a cut too, which BeforeStep sets as the
// transaction begins: when it began plus what is left of the run's retry budget, from which the
// lock watch cancels a wait of the runner's backend that holds readers (a wait for ACCESS
// EXCLUSIVE on a relation, or for any lock while it holds a granted ACCESS EXCLUSIVE on a
// committed relation), and every other wait keeps its lock_timeout. Without that call the
// transaction would run under the cut of the first transaction's last attempt, which an attempt
// that succeeds after a long wait behind the migration lock leaves minutes behind. A migration's
// lock timeout is diagnosed once the transaction has rolled back (pgmigrate.DiagnoseLockTimeout),
// so the diagnosis does not hold the aborted transaction open while it dials and reads.
func (s *Store) migrateTransactionalOn(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn, migrations []pgmigrate.Migration) (*pgmigrate.Migration, error) {
	beforeConnect := s.Pool.Config().BeforeConnect
	if err := run.RetryVersionTableLockTimeouts(ctx, versionTable, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := lockAndPin(ctx, run, tx); err != nil {
				return err
			}
			return pgmigrate.EnsureIdentityColumns(ctx, tx, versionTable, widenVersions)
		})
	}); err != nil {
		return nil, err
	}
	if err := run.BeforeStep("the transaction that applies the migrations not recorded in", versionTable); err != nil {
		return nil, err
	}
	var fixes []pgmigrate.Fix
	var pending *pgmigrate.Migration
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := lockAndPin(ctx, run, tx); err != nil {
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
			if err := run.Exec(ctx, tx, *migration, beforeConnect); err != nil {
				return err
			}
			if err := pgmigrate.Record(ctx, tx, versionTable, *migration); err != nil {
				return err
			}
		}
		return nil
	})
	pgmigrate.DiagnoseLockTimeout(ctx, err)
	if err != nil {
		return nil, err
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return pending, nil
}

func (s *Store) migrateAll(ctx context.Context, fsys fs.FS) (report PendingMembershipReport, resultErr error) {
	migrations, err := pgmigrate.LoadBuilt(fsys, "migrations")
	if err != nil {
		return report, fmt.Errorf("migrations refused, none applied: %w", err)
	}
	// Take the session class before even the transactional prefix can write
	// versions. A competing explicit command does no migration work while waiting.
	runner, release, err := s.migrationRunnerConnection(ctx)
	if err != nil {
		return report, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
		err := release(cleanup)
		cancel()
		if err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("unlock the migration runner: %w", err))
			closeMigrationRunner(ctx, runner)
			return
		}
		// DISCARD ALL would silently free a held lock, so reset only after
		// PostgreSQL has explicitly acknowledged the unlock.
		releaseMigrationConn(ctx, runner)
	}()
	// One run for every step below (pgmigrate.Locking.ForRun): each transactional prefix and
	// each non-transactional migration's attempts share its retry budget.
	run := s.locking.ForRun()
	for {
		pending, err := s.migrateTransactionalOn(ctx, run, runner.Conn(), migrations)
		if err != nil {
			return report, err
		}
		if pending == nil {
			return initializePendingMembership(ctx, run, runner.Conn())
		}
		if err := run.RetryLockTimeouts(ctx, pending.Name, func(ctx context.Context) error {
			return s.applyNonTransactional(ctx, run, runner.Conn(), migrations, *pending)
		}); err != nil {
			return report, err
		}
	}
}

// migrationRunnerConnection owns a dedicated session through every build and
// version record. Each refused try finishes before the clock/context pause: no
// advisory waiter, statement, transaction or snapshot survives between tries.
// A blocking Hold here can deadlock with the holder's concurrent index build.
func (s *Store) migrationRunnerConnection(ctx context.Context) (runner *pgxpool.Conn, release func(context.Context) error, err error) {
	runner, err = s.Pool.Acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func(owned *pgxpool.Conn) {
		if err != nil {
			closeMigrationRunner(ctx, owned)
		}
	}(runner)
	if err = pgmigrate.ResetSession(ctx, runner.Conn()); err != nil {
		return nil, nil, fmt.Errorf("reset the migration runner connection: %w", err)
	}
	c := s.locking.Clock
	if c == nil {
		c = clock.Real()
	}
	pause := 50 * time.Millisecond
	waited := false
	for {
		var acquired bool
		release, acquired, err = advisory.TryHold(ctx, runner.Conn(), advisory.MigrationRunner())
		if err != nil {
			return runner, nil, fmt.Errorf("lock the migration runner: %w", err)
		}
		if acquired {
			return runner, release, nil
		}
		if !waited {
			waited = true
			slog.Info("broker: another explicit migration runner holds the session class; waiting")
		}
		if err = c.Sleep(ctx, pause); err != nil {
			return runner, nil, err
		}
		pause = min(2*pause, time.Second)
	}
}

func closeMigrationRunner(ctx context.Context, conn *pgxpool.Conn) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
	defer cancel()
	_ = conn.Hijack().Close(cleanup)
}

// applyNonTransactional takes the boot-compatible key only around the pre-build
// check and the final recheck/record. ExecNonTransactional runs between those
// transactions on an idle connection: no 8330001 lock or open snapshot survives
// across the build. A failed build records nothing; pgmigrate removes its INVALID
// index before the next attempt. run is migrateAll's Locking for its run.
func (s *Store) applyNonTransactional(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	applied, err := s.recordNonTransactional(ctx, run, conn, migrations, migration, false)
	if err != nil || applied {
		return err
	}
	if err := run.ExecNonTransactional(ctx, conn, migration, s.Pool.Config().BeforeConnect); err != nil {
		return err
	}
	_, err = s.recordNonTransactional(ctx, run, conn, migrations, migration, true)
	return err
}

func (s *Store) recordNonTransactional(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn, migrations []pgmigrate.Migration, migration pgmigrate.Migration, record bool) (bool, error) {
	var applied bool
	var fixes []pgmigrate.Fix
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := lockAndPin(ctx, run, tx); err != nil {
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
