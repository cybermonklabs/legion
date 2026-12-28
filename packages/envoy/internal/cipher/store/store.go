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
	"strings"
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

	// PolicyChangeFault is a test hook for failure between the revision and item writes.
	PolicyChangeFault func(stage string) error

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
	pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "default_transaction_isolation", "read committed")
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
		return inMigrationLockTx(ctx, conn, run, func(tx pgx.Tx) error {
			return pgmigrate.EnsureIdentityColumns(ctx, tx, versionTable, nil)
		})
	}); err != nil {
		return err
	}
	for pos := 0; ; {
		if err := run.BeforeStep("the transaction that applies the migrations not recorded in", versionTable); err != nil {
			return err
		}
		var fixes []pgmigrate.Fix
		err = inMigrationLockTx(ctx, conn, run, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `create table if not exists broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now(), `+pgmigrate.IdentityColumns+`)`); err != nil {
				return fmt.Errorf("create broker_schema_migrations: %w", err)
			}
			if err := pgmigrate.EnsureIdentityColumns(ctx, tx, versionTable, nil); err != nil {
				return err
			}
			recorded, reconciled, err := pgmigrate.ReconcileRecorded(ctx, tx, versionTable, migrations)
			if err != nil {
				return refusedMigrations(versionTable, err)
			}
			fixes = reconciled
			applied := make(map[int]bool, len(recorded))
			for _, row := range recorded {
				applied[row.Version] = true
			}
			for pos < len(migrations) {
				migration := migrations[pos]
				if applied[migration.Version] {
					pos++
					continue
				}
				if migration.NonTransactional {
					break
				}
				if err := run.Exec(ctx, tx, migration, s.Pool.Config().BeforeConnect); err != nil {
					return err
				}
				if err := pgmigrate.Record(ctx, tx, versionTable, migration); err != nil {
					return err
				}
				pos++
			}
			return nil
		})
		pgmigrate.DiagnoseLockTimeout(ctx, err)
		if err != nil {
			return err
		}
		pgmigrate.LogFixes(versionTable, fixes)
		if pos == len(migrations) {
			break
		}
		migration := migrations[pos]
		if err := run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
			if err := run.ExecNonTransactional(ctx, conn.Conn(), migration, s.Pool.Config().BeforeConnect); err != nil {
				return err
			}
			var fixes []pgmigrate.Fix
			err := inMigrationLockTx(ctx, conn, run, func(tx pgx.Tx) error {
				applied, reconciled, err := pgmigrate.RecheckRecorded(ctx, tx, versionTable, migrations, migration)
				if err != nil {
					return refusedMigrations(versionTable, err)
				}
				fixes = reconciled
				if applied {
					return nil
				}
				return pgmigrate.Record(ctx, tx, versionTable, migration)
			})
			if err == nil {
				pgmigrate.LogFixes(versionTable, fixes)
			}
			return err
		}); err != nil {
			return fmt.Errorf("apply migration %d: %w", migration.Version, err)
		}
		pos++
	}
	return nil
}

func inMigrationLockTx(ctx context.Context, conn *pgxpool.Conn, locking pgmigrate.Locking, fn func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, int64(8330001)); err != nil {
			return fmt.Errorf("lock migrations: %w", err)
		}
		if err := locking.Pin(ctx, tx); err != nil {
			return fmt.Errorf("pin the runner's settings: %w", err)
		}
		return fn(tx)
	})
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
	check, err := pgmigrate.CheckVersions(ctx, conn.Conn(), migrations, versionTable)
	if err != nil {
		return nil, err
	}
	// The report prints each refusal as it holds it, so the broker's words are put in here, where
	// `envoy-broker versions` and a boot say the same thing about one database.
	for i, refusal := range check.Refusals {
		check.Refusals[i] = refusedMigrations(versionTable, refusal)
	}
	return check, nil
}

// refusedMigrations is a migration the runner refused, in the broker's own words. The runner is
// shared with Dispatch and tells its operators to reset the database, which is no remedy here: a
// broker's database holds somebody's work, and a development database that ran another build of
// a migration is that build's, not ours to drop. Anything that is no refusal keeps the runner's
// own label.
func refusedMigrations(table string, err error) error {
	if !pgmigrate.IsRefusal(err) {
		return pgmigrate.Labelled(table, err)
	}
	return &migrationRefusal{table: table, err: err}
}

// migrationRefusal wraps the runner's refusal. Unwrap answers it, so pgmigrate.IsRefusal and
// errors.As read it as before; Error is the broker's text and never the runner's.
type migrationRefusal struct {
	table string
	err   error
}

func (r *migrationRefusal) Unwrap() error { return r.err }

func (r *migrationRefusal) Error() string {
	refusals := refusalsOf(r.err)
	if len(refusals) == 0 {
		return pgmigrate.Labelled(r.table, r.err).Error()
	}
	said := make([]string, 0, len(refusals))
	for _, refusal := range refusals {
		version := refusal.Recorded.Version
		text := ""
		if refusal.Text && refusal.Recorded.Applied != "" {
			text = ", and the text applied under it has sha256 " + refusal.Recorded.Applied
		}
		said = append(said, fmt.Sprintf(
			"version %d: this database records %s, and this build's file of version %d is %s%s. No migration was applied and nothing in this database was changed. Another build made this database, and this build may not be able to read what it made. To go on, start the build that wrote it on this database again, or give this build a database of its own",
			version, refusal.Recorded.Identity, version, refusal.File.Identity(), text))
	}
	return "migrations refused, none applied: " + strings.Join(said, "; ")
}

// refusalsOf is every refusal in err, which the runner joins into one.
func refusalsOf(err error) []*pgmigrate.Refusal {
	var found []*pgmigrate.Refusal
	var walk func(error)
	walk = func(err error) {
		if err == nil {
			return
		}
		if refusal, ok := err.(*pgmigrate.Refusal); ok {
			found = append(found, refusal)
			return
		}
		switch held := err.(type) {
		case interface{ Unwrap() []error }:
			for _, one := range held.Unwrap() {
				walk(one)
			}
		case interface{ Unwrap() error }:
			walk(held.Unwrap())
		}
	}
	walk(err)
	return found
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
