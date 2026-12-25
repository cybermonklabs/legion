package store

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

// Every file in migrations, so pgmigrate.Load judges each one; pgmigratetest.CheckEmbedsEveryFile
// states why the pattern is all:migrations and holds the tree to it.
//
//go:embed all:migrations
var migrationFiles embed.FS

type Store struct {
	Pool *pgxpool.Pool

	locking pgmigrate.Locking

	mu     sync.Mutex
	closed bool
	listen *pgxpool.Pool
}

type TokenMinter func(ctx context.Context, endpoint, user string) (string, error)

type Option func(*pgxpool.Config)

func WithTokenMinter(mint TokenMinter) Option {
	return func(config *pgxpool.Config) {
		config.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
			token, err := mint(ctx, net.JoinHostPort(cc.Host, strconv.Itoa(int(cc.Port))), cc.User)
			if err != nil {
				return fmt.Errorf("mint the sign-in token for database user %s at %s: %w", cc.User, cc.Host, err)
			}
			cc.Password = token
			return nil
		}
	}
}

const DSNSetting = "BROKER_DATABASE_URL"

func Open(ctx context.Context, databaseURL string, opts ...Option) (*Store, error) {
	if err := pgdsn.Refusal(DSNSetting, databaseURL); err != nil {
		return nil, err
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	for _, opt := range opts {
		opt(config)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	return &Store{Pool: pool}, nil
}

func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

const listenerPoolSize = 1

func (s *Store) Listener(ctx context.Context) (*pgx.Conn, error) {
	pool, err := s.listenerPool()
	if err != nil {
		return nil, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return conn.Hijack(), nil
}

var ErrClosed = errors.New("store is closed")

func (s *Store) listenerPool() (*pgxpool.Pool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	if s.listen != nil {
		return s.listen, nil
	}
	config := s.Pool.Config().Copy()
	config.MaxConns = listenerPoolSize
	config.MinConns = 0
	config.MinIdleConns = 0
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open the listener connection pool: %w", err)
	}
	s.listen = opened
	return opened, nil
}

func (s *Store) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	listen := s.listen
	s.listen = nil
	s.mu.Unlock()
	if listen != nil {
		listen.Close()
	}
	s.Pool.Close()
}

func (s *Store) Migrate(ctx context.Context) error {
	return s.migrateWith(ctx, migrationFiles, earlierTexts)
}

var earlierTexts = pgmigrate.EarlierTexts{Versions: map[int]string{
	63: "a499b256c945f6414b8c4beb1d68945f1a515cb369639d45aa1aeed469296201",
}}

func MigrationsDigest() (string, error) {
	h := sha256.New()
	err := fs.WalkDir(migrationFiles, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := migrationFiles.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", path, len(data))
		h.Write(data)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("digest the embedded migrations: %w", err)
	}
	migrations, err := loadMigrationSet(migrationFiles, earlierTexts)
	if err != nil {
		return "", fmt.Errorf("load the embedded migrations: %w", err)
	}
	digest := sha256.New()
	fmt.Fprintf(digest, "%s\x00", hex.EncodeToString(h.Sum(nil)))
	for _, migration := range migrations {
		fmt.Fprintf(digest, "%d %s\n", migration.Version, migration.AppliedChecksum())
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

const versionTable = "broker_schema_migrations"

const mixedMigrationLockKey int64 = 8330002

func (s *Store) lockMixedMigrations(ctx context.Context, conn *pgx.Conn) error {
	clk := s.locking.Clock
	if clk == nil {
		clk = clock.Real()
	}
	pause := 50 * time.Millisecond
	waited := false
	for {
		var granted bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, pgx.QueryExecModeExec, mixedMigrationLockKey).Scan(&granted); err != nil {
			return fmt.Errorf("lock migrations: %w", err)
		}
		if granted {
			return nil
		}
		if !waited {
			slog.Info("broker: another runner holds the mixed migration lock; waiting")
			waited = true
		}
		if err := clk.Sleep(ctx, pause); err != nil {
			return err
		}
		pause = min(2*pause, time.Second)
	}
}

func (s *Store) migrate(ctx context.Context, fsys fs.FS) error {
	return s.migrateWith(ctx, fsys, pgmigrate.EarlierTexts{})
}

func loadMigrationSet(fsys fs.FS, texts pgmigrate.EarlierTexts) ([]pgmigrate.Migration, error) {
	migrations, err := pgmigrate.LoadBuilt(fsys, "migrations")
	if err != nil {
		return nil, err
	}
	if err := pgmigrate.RecordEarlierTexts(migrations, texts); err != nil {
		return nil, err
	}
	return migrations, nil
}

func (s *Store) migrateWith(ctx context.Context, fsys fs.FS, texts pgmigrate.EarlierTexts) (err error) {
	migrations, err := loadMigrationSet(fsys, texts)
	if err != nil {
		return fmt.Errorf("migrations refused, none applied: %w", err)
	}
	hasConcurrent := false
	for _, migration := range migrations {
		if migration.Baseline != nil {
			return fmt.Errorf("migrations refused, none applied: broker migration %s is a baseline, which this runner does not execute", migration.Name)
		}
		hasConcurrent = hasConcurrent || migration.NonTransactional
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer releaseMigrationConn(ctx, conn)
	if hasConcurrent {
		if err := s.lockMixedMigrations(ctx, conn.Conn()); err != nil {
			return err
		}
		defer func() {
			unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
			defer cancel()
			var unlocked bool
			unlockErr := conn.QueryRow(unlockCtx, `select pg_advisory_unlock($1)`, mixedMigrationLockKey).Scan(&unlocked)
			if unlockErr != nil {
				err = errors.Join(err, fmt.Errorf("unlock migrations: %w", unlockErr))
			} else if !unlocked {
				err = errors.Join(err, errors.New("unlock migrations: session did not hold the migration lock"))
			}
		}()
	}
	run := s.locking.ForRun()
	if err := run.RetryVersionTableLockTimeouts(ctx, versionTable, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := lockAndPin(ctx, run, tx); err != nil {
				return err
			}
			return pgmigrate.EnsureIdentityColumns(ctx, tx, versionTable, nil)
		})
	}); err != nil {
		return err
	}
	checkedConcurrent := false
	for {
		if err := run.BeforeStep("the transaction that applies the migrations not recorded in", versionTable); err != nil {
			return err
		}
		var fixes []pgmigrate.Fix
		var next *pgmigrate.Migration
		var committed []pgmigrate.Migration
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := lockAndPin(ctx, run, tx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `create table if not exists broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now(), `+pgmigrate.IdentityColumns+`)`); err != nil {
				return fmt.Errorf("create broker_schema_migrations: %w", err)
			}
			if err := pgmigrate.EnsureIdentityColumns(ctx, tx, versionTable, nil); err != nil {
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
			if hasConcurrent && !checkedConcurrent {
				for _, migration := range migrations {
					if migration.NonTransactional && !applied[migration.Version] {
						if _, err := pgmigrate.Load(fsys, "migrations"); err != nil {
							return fmt.Errorf("migrations refused, none applied: %w", err)
						}
						break
					}
				}
				checkedConcurrent = true
			}
			plan := pgmigrate.PlanRun(migrations, applied, func(int) bool { return true }, pgmigrate.NormalRun)
			for _, migration := range plan.Steps {
				if applied[migration.Version] {
					if err := pgmigrate.RepairSuperseded(ctx, tx, versionTable, migrations, migration); err != nil {
						return err
					}
					committed = append(committed, migration)
					continue
				}
				if migration.NonTransactional {
					copy := migration
					next = &copy
					break
				}
				if err := run.Exec(ctx, tx, migration, s.Pool.Config().BeforeConnect); err != nil {
					return err
				}
				if err := pgmigrate.RecordSuperseding(ctx, tx, versionTable, migrations, migration); err != nil {
					return err
				}
				committed = append(committed, migration)
			}
			return nil
		})
		pgmigrate.DiagnoseLockTimeout(ctx, err)
		if err != nil {
			return err
		}
		pgmigrate.LogFixes(versionTable, fixes)
		for _, migration := range committed {
			pgmigrate.LogSuperseded(ctx, conn, versionTable, migrations, migration)
		}
		if next == nil {
			break
		}
		migration := *next
		if err := run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
			for _, old := range migrations {
				newer, superseded := pgmigrate.SupersededBy(migrations, old)
				if superseded && newer.Version == migration.Version {
					old.AppliedAs = migration.AppliedChecksum()
					if err := pgmigrate.Record(ctx, conn, versionTable, old); err != nil {
						return err
					}
				}
			}
			if err := run.ExecNonTransactional(ctx, conn.Conn(), migration, s.Pool.Config().BeforeConnect); err != nil {
				return err
			}
			var fixes []pgmigrate.Fix
			err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := lockAndPin(ctx, run, tx); err != nil {
					return err
				}
				applied, reconciled, err := pgmigrate.RecheckRecorded(ctx, tx, versionTable, migrations, migration)
				if err != nil {
					return pgmigrate.Labelled(versionTable, err)
				}
				fixes = reconciled
				if applied {
					return pgmigrate.RepairSuperseded(ctx, tx, versionTable, migrations, migration)
				}
				return pgmigrate.RecordSuperseding(ctx, tx, versionTable, migrations, migration)
			})
			if err == nil {
				pgmigrate.LogFixes(versionTable, fixes)
				pgmigrate.LogSuperseded(ctx, conn, versionTable, migrations, migration)
			}
			return err
		}); err != nil {
			return fmt.Errorf("apply migration %d: %w", migration.Version, err)
		}
	}
	return nil
}

func lockAndPin(ctx context.Context, locking pgmigrate.Locking, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, int64(8330001)); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}
	if err := locking.Pin(ctx, tx); err != nil {
		return fmt.Errorf("pin the runner's settings: %w", err)
	}
	return nil
}

func (s *Store) CheckVersions(ctx context.Context) (*pgmigrate.VersionCheck, error) {
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer conn.Release()
	return pgmigrate.CheckVersions(ctx, conn.Conn(), migrations, versionTable)
}

func releaseMigrationConn(ctx context.Context, conn *pgxpool.Conn) {
	if conn.Conn().IsClosed() {
		conn.Release()
		return
	}
	resetCtx, resetCancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
	defer resetCancel()
	err := pgmigrate.ResetSession(resetCtx, conn.Conn())
	if err == nil {
		conn.Release()
		return
	}
	slog.Warn("broker: the migration connection's session reset failed; the connection is closed, not given back to the pool", "error", err)
	closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
	defer closeCancel()
	_ = conn.Hijack().Close(closeCtx)
}
