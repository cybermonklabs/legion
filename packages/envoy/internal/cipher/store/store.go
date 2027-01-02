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
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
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
	beside map[besideFor]*pgxpool.Pool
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

// poolConnections is how many connections Pool has where databaseURL names no pool_max_conns. pgxpool would take
// the number of processors, which says nothing of how many requests wait for the database at once.
const poolConnections = 10

func Open(ctx context.Context, databaseURL string, opts ...Option) (*Store, error) {
	st, err := New(ctx, DSNSetting, databaseURL, append([]Option{poolSizeFor(databaseURL)}, opts...)...)
	if err != nil {
		return nil, err
	}
	if err := st.Pool.Ping(ctx); err != nil {
		st.Close()
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	return st, nil
}

// poolSizeFor leaves the size of a databaseURL that names one. pgxpool takes pool_max_conns out of what it parses, so
// pgx's own parser says whether it was there.
func poolSizeFor(databaseURL string) Option {
	return func(config *pgxpool.Config) {
		parsed, err := pgx.ParseConfig(databaseURL)
		if err != nil {
			return
		}
		if _, named := parsed.RuntimeParams["pool_max_conns"]; !named {
			config.MaxConns = poolConnections
		}
	}
}

// New is Open without the first connection, so it answers a Store while the database is away. setting
// names the setting that holds databaseURL in each error. Its pool has pgxpool's own size where databaseURL names
// none.
func New(ctx context.Context, setting, databaseURL string, opts ...Option) (*Store, error) {
	if err := pgdsn.Refusal(setting, databaseURL); err != nil {
		return nil, err
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(setting, databaseURL, err)
	}
	pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "default_transaction_isolation", "read committed")
	// The statement that reads each token of a large introspection is priced far above what it costs, and
	// PostgreSQL would compile it again at each call, for longer than it runs.
	pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "jit", "off")
	config.ConnConfig.OnNotice = pgmigrate.LogWarning
	checkAfterABreak(config)
	for _, opt := range opts {
		opt(config)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(setting, databaseURL, err)
	}
	return &Store{Pool: pool}, nil
}

func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (s *Store) Listener(ctx context.Context) (*pgx.Conn, error) {
	pool, err := s.besidePool(listening)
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

// besideFor is what a pool beside Pool is for, and how many connections it has. Such work has to reach the database
// also while requests hold each connection of Pool. Each pool opens at its first use, and Close closes it.
type besideFor struct {
	work        string
	connections int32
}

var (
	listening    = besideFor{"the listener", 1}
	operatorEnds = besideFor{"the ends of the operator", 1}
	beats        = besideFor{"the beat", 1}
	endedRights  = besideFor{"the ended rights", 1}
	losses       = besideFor{"the losses of access", 1}
	shortReads   = besideFor{"the short reads", 2}
)

// Aside has the connection over which an end of the operator is checked and stored.
func (s *Store) Aside() (*pgxpool.Pool, error) { return s.besidePool(operatorEnds) }

// ForBeats has the connection of the serving clock (enroll.ServingClock).
func (s *Store) ForBeats() (*pgxpool.Pool, error) { return s.besidePool(beats) }

// ForEndedRights has the connection over which a look reads what ended and forgets what it handed on.
func (s *Store) ForEndedRights() (*pgxpool.Pool, error) { return s.besidePool(endedRights) }

// ForLosses has the connection over which a loss of access is stored. A loss holds it while it waits for the trades
// that share its locks, so nothing else may wait for this one.
func (s *Store) ForLosses() (*pgxpool.Pool, error) { return s.besidePool(losses) }

// ForShortReads has the connections of oauthstore.WithShortReads. Nothing waits long for a lock on them, since every
// sign-in at the hub needs one.
func (s *Store) ForShortReads() (*pgxpool.Pool, error) { return s.besidePool(shortReads) }

// PoolFor is the pool for what ctx reads: the one of ForShortReads for a context of oauthstore.WithShortReads, and
// else Pool. A store that is closed has no short reads, and its Pool says that it is closed.
func (s *Store) PoolFor(ctx context.Context) *pgxpool.Pool {
	if oauthstore.HasShortReads(ctx) {
		if pool, err := s.ForShortReads(); err == nil {
			return pool
		}
	}
	return s.Pool
}

func (s *Store) besidePool(work besideFor) (*pgxpool.Pool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	if opened := s.beside[work]; opened != nil {
		return opened, nil
	}
	config := s.Pool.Config().Copy()
	config.MaxConns = work.connections
	config.MinConns = 0
	config.MinIdleConns = 0
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open the connections of %s beside the pool: %w", work.work, err)
	}
	if s.beside == nil {
		s.beside = map[besideFor]*pgxpool.Pool{}
	}
	s.beside[work] = opened
	return opened, nil
}

func (s *Store) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	beside := s.beside
	s.beside = nil
	s.mu.Unlock()
	for _, pool := range beside {
		pool.Close()
	}
	s.Pool.Close()
}

func (s *Store) Migrate(ctx context.Context) error {
	return s.MigrateSet(ctx, ownMigrations)
}

// MigrationSet is a list of migrations and the table in which a database records the ones that it ran.
type MigrationSet struct {
	Files   fs.FS // the migrations are in its directory "migrations"
	Table   string
	Earlier pgmigrate.EarlierTexts
}

var ownMigrations = MigrationSet{Files: migrationFiles, Table: versionTable, Earlier: earlierTexts}

var earlierTexts = pgmigrate.EarlierTexts{Versions: map[int]string{
	63: "a499b256c945f6414b8c4beb1d68945f1a515cb369639d45aa1aeed469296201",
}}

func MigrationsDigest() (string, error) { return ownMigrations.Digest() }

// Digest is one value over the text of each migration of the set and over what a database records of it.
func (set MigrationSet) Digest() (string, error) {
	h := sha256.New()
	err := fs.WalkDir(set.Files, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(set.Files, path)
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
	migrations, err := set.load()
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
	return s.MigrateSet(ctx, MigrationSet{Files: fsys, Table: versionTable})
}

func (set MigrationSet) load() ([]pgmigrate.Migration, error) {
	migrations, err := pgmigrate.LoadBuilt(set.Files, "migrations")
	if err != nil {
		return nil, err
	}
	if err := pgmigrate.RecordEarlierTexts(migrations, set.Earlier); err != nil {
		return nil, err
	}
	return migrations, nil
}

// MigrateSet applies the migrations of set that set.Table does not record.
func (s *Store) MigrateSet(ctx context.Context, set MigrationSet) (err error) {
	migrations, err := set.load()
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
	if err := run.RetryVersionTableLockTimeouts(ctx, set.Table, func(ctx context.Context) error {
		return inMigrationLockTx(ctx, conn, run, func(tx pgx.Tx) error {
			return pgmigrate.EnsureIdentityColumns(ctx, tx, set.Table, nil)
		})
	}); err != nil {
		return err
	}
	for pos := 0; ; {
		if err := run.BeforeStep("the transaction that applies the migrations not recorded in", set.Table); err != nil {
			return err
		}
		var fixes []pgmigrate.Fix
		err = inMigrationLockTx(ctx, conn, run, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `create table if not exists `+pgx.Identifier{set.Table}.Sanitize()+` (version integer primary key, applied_at timestamptz not null default now(), `+pgmigrate.IdentityColumns+`)`); err != nil {
				return fmt.Errorf("create %s: %w", set.Table, err)
			}
			if err := pgmigrate.EnsureIdentityColumns(ctx, tx, set.Table, nil); err != nil {
				return err
			}
			recorded, reconciled, err := pgmigrate.ReconcileRecorded(ctx, tx, set.Table, migrations)
			if err != nil {
				return pgmigrate.Labelled(set.Table, err)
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
				if err := pgmigrate.Record(ctx, tx, set.Table, migration); err != nil {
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
		pgmigrate.LogFixes(set.Table, fixes)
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
				applied, reconciled, err := pgmigrate.RecheckRecorded(ctx, tx, set.Table, migrations, migration)
				if err != nil {
					return pgmigrate.Labelled(set.Table, err)
				}
				fixes = reconciled
				if applied {
					return nil
				}
				return pgmigrate.Record(ctx, tx, set.Table, migration)
			})
			if err == nil {
				pgmigrate.LogFixes(set.Table, fixes)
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
	return s.CheckSetVersions(ctx, ownMigrations)
}

// CheckSetVersions reads what set.Table records against the migrations of set, and writes nothing.
func (s *Store) CheckSetVersions(ctx context.Context, set MigrationSet) (*pgmigrate.VersionCheck, error) {
	migrations, err := pgmigrate.Load(set.Files, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer conn.Release()
	return pgmigrate.CheckVersions(ctx, conn.Conn(), migrations, set.Table)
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
