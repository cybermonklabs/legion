package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/migrationid"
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

// migrateServing is the serving boot's run, on one connection: each transactional prefix, and each
// pending file of the closed numbered set (closedConcurrentVersions) under
// advisory.MixedMigration() (applyPending). It returns the first pending non-transactional file
// outside that set, which it never starts. The initial ALTER commits in its own short
// transaction, so its ACCESS EXCLUSIVE lock is gone before any pending migration runs. Each
// transaction takes advisory.Migrate() at transaction level (lockAndPin), the key the previous
// release takes too, never at session level. The boot is one run (pgmigrate.Locking.ForRun):
// all its steps share one retry budget.
func (s *Store) migrateServing(ctx context.Context, fsys fs.FS, migrations []pgmigrate.Migration) (*pgmigrate.Migration, error) {
	shared, err := closedConcurrentVersions()
	if err != nil {
		return nil, err
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	// The backend may still hold the mixed-migration key after an uncertain answer.
	discard := false
	defer func() {
		if discard {
			closeMigrationRunner(ctx, conn)
			return
		}
		releaseMigrationConn(ctx, conn)
	}()
	run := s.locking.ForRun()
	check := servingPending(fsys, shared)
	for {
		pending, err := s.migrateTransactionalOn(ctx, run, conn.Conn(), migrations, check)
		if err != nil || pending == nil || !shared[pending.Version] {
			return pending, err
		}
		uncertain, err := s.applyPending(ctx, run, conn.Conn(), migrations, *pending)
		discard = uncertain
		if err != nil {
			return nil, err
		}
	}
}

// migrateTransactionalOn also serves the explicit runner, which already owns
// its one connection. It must not borrow a second slot from a size-one pool.
// run is the caller's run (pgmigrate.Locking.ForRun), so every step of one run
// spends one retry budget. The second transaction is a step no retry begins, so
// BeforeStep gives it the cut of what is left of that budget, and its lock
// timeout is diagnosed once it has rolled back (pgmigrate.DiagnoseLockTimeout).
// check reads what the version table records inside that transaction, before anything applies.
// Where it is due, the transaction rolls back and the set is parsed with no transaction open:
// Open's idle_in_transaction_session_timeout ends a session whose transaction waits on Go's work,
// and the parse is Go's work alone, which a slow or loaded process stretches past that timeout.
func (s *Store) migrateTransactionalOn(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn, migrations []pgmigrate.Migration, check *pendingCheck) (*pgmigrate.Migration, error) {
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
	for {
		if err := run.BeforeStep("the transaction that applies the migrations not recorded in", versionTable); err != nil {
			return nil, err
		}
		var fixes []pgmigrate.Fix
		var pending, due *pgmigrate.Migration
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
			if due = check.due(migrations, applied); due != nil {
				return errParseFirst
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
		if errors.Is(err, errParseFirst) {
			if err := check.parse(*due); err != nil {
				return nil, fmt.Errorf("migrations refused, none applied: %w", err)
			}
			continue
		}
		pgmigrate.DiagnoseLockTimeout(ctx, err)
		if err != nil {
			return nil, err
		}
		pgmigrate.LogFixes(versionTable, fixes)
		return pending, nil
	}
}

// errParseFirst rolls back the transaction that found a pending build in a set not yet parsed.
var errParseFirst = errors.New("the migration set is parsed before anything applies")

// migrateAll is the explicit migrate command's run. It holds advisory.MigrationRunner() for the
// whole run and takes advisory.MixedMigration() second, only around a file of the closed numbered
// set (applyPending).
func (s *Store) migrateAll(ctx context.Context, fsys fs.FS) (resultErr error) {
	migrations, err := pgmigrate.LoadBuilt(fsys, "migrations")
	if err != nil {
		return fmt.Errorf("migrations refused, none applied: %w", err)
	}
	// Take the session class before even the transactional prefix can write
	// versions. A competing explicit command does no migration work while waiting.
	runner, release, err := s.migrationRunnerConnection(ctx)
	if err != nil {
		return err
	}
	// The backend may still hold the mixed-migration key after an uncertain answer.
	discard := false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
		err := release(cleanup)
		cancel()
		if err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("unlock the migration runner: %w", err))
		}
		if err != nil || discard {
			closeMigrationRunner(ctx, runner)
			return
		}
		// DISCARD ALL would silently free a held lock, so reset only after
		// PostgreSQL has explicitly acknowledged the unlock.
		releaseMigrationConn(ctx, runner)
	}()
	// One run spans every step after the session class is held: the waits of
	// each transactional prefix and each concurrent build share its budget.
	run := s.locking.ForRun()
	check := validatePending(fsys, func(pgmigrate.Migration) bool { return true })
	for {
		pending, err := s.migrateTransactionalOn(ctx, run, runner.Conn(), migrations, check)
		if err != nil || pending == nil {
			return err
		}
		uncertain, err := s.applyPending(ctx, run, runner.Conn(), migrations, *pending)
		discard = uncertain
		if err != nil {
			return err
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
	pause := s.tryHoldPause()
	for {
		var acquired bool
		release, acquired, err = advisory.TryHold(ctx, runner.Conn(), advisory.MigrationRunner())
		if err != nil {
			return runner, nil, fmt.Errorf("lock the migration runner: %w", err)
		}
		if acquired {
			return runner, release, nil
		}
		if err = pause.wait(ctx, "broker: another explicit migration runner holds the session class; waiting"); err != nil {
			return runner, nil, err
		}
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
// index before the next attempt. run is migrateAll's run, whose budget each
// attempt spends.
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

// applyPending builds one pending concurrent migration. A file of the closed numbered set is one
// an earlier release's boot also builds, while it holds advisory.MixedMigration(). So that file's
// check, build and version record run under that key, and the key is unlocked before anything
// else: that boot takes the key whenever its set holds a concurrent file, so holding it through an
// unrelated build would hold that boot too. uncertain reports an acquisition or unlock whose
// answer leaves the backend's locks unknown.
func (s *Store) applyPending(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn, migrations []pgmigrate.Migration, pending pgmigrate.Migration) (uncertain bool, err error) {
	shared, err := closedConcurrentVersions()
	if err != nil {
		return false, err
	}
	if shared[pending.Version] {
		var unlock func(context.Context) error
		unlock, err = s.holdMixedMigration(ctx, conn)
		if err != nil {
			return true, err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
			defer cancel()
			if unlockErr := unlock(cleanup); unlockErr != nil {
				uncertain = true
				err = errors.Join(err, fmt.Errorf("unlock the mixed migration key: %w", unlockErr))
			}
		}()
	}
	return false, run.RetryLockTimeouts(ctx, pending.Name, func(ctx context.Context) error {
		return s.applyNonTransactional(ctx, run, conn, migrations, pending)
	})
}

// holdMixedMigration polls as migrationRunnerConnection does. The earlier release's boot builds
// while it holds this key, so a blocked waiter's snapshot here could stall that build.
func (s *Store) holdMixedMigration(ctx context.Context, conn *pgx.Conn) (release func(context.Context) error, err error) {
	pause := s.tryHoldPause()
	for {
		var acquired bool
		release, acquired, err = advisory.TryHold(ctx, conn, advisory.MixedMigration())
		if err != nil {
			return nil, fmt.Errorf("lock the mixed migration key: %w", err)
		}
		if acquired {
			return release, nil
		}
		if err := pause.wait(ctx, "broker: an earlier broker's mixed migration runner holds its key; waiting"); err != nil {
			return nil, err
		}
	}
}

// tryHoldPause paces one owner's refused TryHold attempts on the Locking's clock, from 50 ms
// doubling to 1 s, and logs the first wait once.
type tryHoldPause struct {
	clock  clock.Clock
	next   time.Duration
	waited bool
}

func (s *Store) tryHoldPause() *tryHoldPause {
	c := s.locking.Clock
	if c == nil {
		c = clock.Real()
	}
	return &tryHoldPause{clock: c, next: 50 * time.Millisecond}
}

func (p *tryHoldPause) wait(ctx context.Context, message string) error {
	if !p.waited {
		p.waited = true
		slog.Info(message)
	}
	if err := p.clock.Sleep(ctx, p.next); err != nil {
		return err
	}
	p.next = min(2*p.next, time.Second)
	return nil
}

// closedConcurrentVersions are the concurrent files of the broker's closed numbered set, those an
// earlier release's boot also builds. migrationid.ClosedAt finds where the series closed, and no
// numbered file joins a closed series, so the set never grows: 0061 and 0062.
var closedConcurrentVersions = sync.OnceValues(func() (map[int]bool, error) {
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	versions := make(map[int]string, len(migrations))
	for _, migration := range migrations {
		versions[migration.Version] = migration.Name
	}
	closedAt, err := migrationid.ClosedAt(versions)
	if err != nil {
		return nil, err
	}
	shared := make(map[int]bool)
	for _, migration := range migrations {
		if migration.NonTransactional && migration.Version <= closedAt {
			shared[migration.Version] = true
		}
	}
	return shared, nil
})

// pendingCheck parses the whole set with pgmigrate.Load once a pending migration that builds
// selects is found, before the run applies anything: the parse costs about 1.7 s of CPU and
// 220 MiB of heap, so a run that builds nothing skips it, and a run parses at most once.
type pendingCheck struct {
	builds func(pgmigrate.Migration) bool
	load   func() error
	parsed bool
	// logged says the run logs each parse once Load has returned: the serving boot's (servingPending).
	logged bool
}

func validatePending(fsys fs.FS, builds func(pgmigrate.Migration) bool) *pendingCheck {
	return &pendingCheck{builds: builds, load: func() error {
		_, err := pgmigrate.Load(fsys, "migrations")
		return err
	}}
}

// servingPending is the serving boot's check: it parses only for a pending file of shared, the
// closed numbered set, and then logs a line naming that file, which tells this switch apart from a
// boot that read its whole set with Load (pgmigrate.Load logs a line of its own either way).
// Explicit migrate parses for any pending concurrent file, which that line's words would misstate.
func servingPending(fsys fs.FS, shared map[int]bool) *pendingCheck {
	check := validatePending(fsys, func(m pgmigrate.Migration) bool { return shared[m.Version] })
	check.logged = true
	return check
}

// due answers the first migration applied leaves pending that builds selects, in a set not parsed
// yet, and nil when the parse is not due.
func (c *pendingCheck) due(migrations []pgmigrate.Migration, applied map[int]bool) *pgmigrate.Migration {
	if c.parsed {
		return nil
	}
	i := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool {
		return m.NonTransactional && !applied[m.Version] && c.builds(m)
	})
	if i < 0 {
		return nil
	}
	return &migrations[i]
}

// pending is the migration that made the parse due, which the serving boot's line names.
func (c *pendingCheck) parse(pending pgmigrate.Migration) error {
	if err := c.load(); err != nil {
		return err
	}
	c.parsed = true
	if c.logged {
		slog.Info("broker: the serving boot parsed the migration set, since a file of the closed numbered set is pending",
			"migration", pending.Name)
	}
	return nil
}
