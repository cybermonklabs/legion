// Package store owns the broker's Postgres pool and schema migrations. It reconciles recorded
// identities before applying a migration. Contiguous transactional migrations commit together;
// a concurrent index runs outside a transaction and is recorded separately. A session-level
// advisory lock serializes mixed runners without making an older runner wait inside its transaction.
// LoadBuilt skips the expensive PostgreSQL parser at ordinary boots; a boot with a pending
// concurrent migration validates the set with Load before it applies any migration.
// The broker's migrations run on PostgreSQL 16 and later; production runs PostgreSQL 18.
// The migration connection is reset before it returns to the pool.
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

	"github.com/sjawhar/envoy/internal/clock"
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

	// locking is the lock discipline migrate applies the broker's migrations under
	// (pgmigrate.Locking): the lock_timeout each of its lock waits runs under, the budget its
	// timed-out attempts at its step on the version table and the pauses between them may spend,
	// and the clock its pause between attempts, that budget and its lock watch run on. Its zero
	// value is production's, pgmigrate.LockTimeout retried within pgmigrate.LockTimeoutRetryBudget
	// on clock.Real(), and Open leaves it zero. A test of this package sets it on the Store it
	// opened: a shorter Timeout, which Postgres counts as it counts production's, a shorter
	// RetryBudget, so a holder that stays fails the boot within the test, and a fake clock it moves
	// past each pause.
	locking pgmigrate.Locking

	// mu guards listen, the one-connection pool Listener opens on first use, so two callers
	// cannot open two of them, and closed, so a dial after Close opens no pool nobody closes.
	mu     sync.Mutex
	closed bool
	listen *pgxpool.Pool
}

// TokenMinter mints the password one new connection signs in with, for the host:port it dials
// and the database user it signs in as.
type TokenMinter func(ctx context.Context, endpoint, user string) (string, error)

// Option configures the pool Open makes.
type Option func(*pgxpool.Config)

// WithTokenMinter signs every new connection in with a password mint makes for it, set in the
// pool's BeforeConnect, so a connection the pool opens an hour after startup brings a token as
// fresh as the first one's: an RDS IAM token is good for 15 minutes from its mint and is checked
// only at sign-in, so a connection outlives the token it signed in with but a new one cannot
// reuse it. The migration lock watch's own connection signs in the same way (Migrate).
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

// DSNSetting names the setting the broker's DSN comes from, as Open's refusals name it (pgdsn).
const DSNSetting = "BROKER_DATABASE_URL"

// Open opens the pool databaseURL names, configured by opts, and pings it. A URL holding an "@"
// after its user part, where a password holding an "@" or a "/" leaves part of itself, is refused
// by DSNSetting alone before anything connects (pgdsn.Refusal), and every failure to parse, open
// or reach the database is named without the URL's password (pgdsn.ConnectError), since cipherd
// logs it.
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

// IsUniqueViolation reports whether err is Postgres's unique_violation (23505).
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// listenerPoolSize bounds the pool Listener takes its connection from. One listener dials
// through it - the cross-pod secret-reread fan-out (internal/cipher/reread) - and the connection
// is hijacked as soon as it is opened, so it leaves with its caller and the pool holds none
// between dials: what this bounds is dials in flight, not connections held.
const listenerPoolSize = 1

// Listener returns one connection of its own for LISTEN, from a one-connection pool opened from
// the shared pool's own configuration and hijacked, so it holds no connection of the shared pool
// and the caller owns, and closes, what it gets. The pool is opened on first use and kept, so
// every redial of a listener mints its own connection through it.
//
// Opening it from s.Pool.Config() rather than from the database URL is what keeps BeforeConnect -
// the RDS IAM token minter WithTokenMinter installs - minting a fresh token for every redial; a
// pgxpool.New on the raw URL would carry no minter and sign in with no password at all once the
// first token lapsed.
//
// What it costs: one extra Postgres connection per broker pod, outside the count pool_max_conns
// sizes, held for the life of the process, since a LISTEN lives on its connection and a pooled
// one would end the subscription when the pool recycled it. That connection also needs a
// session-mode path to Postgres: a transaction pooler hands each transaction whichever backend
// is free, which can carry no LISTEN. The deployment's path is a TLS tunnel that keeps each
// client connection its own session, not a pooler, so this holds there.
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

// ErrClosed is a listener asked for after the store was closed.
var ErrClosed = errors.New("store is closed")

// listenerPool opens the listener pool on first use, under mu for the whole check-and-open.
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
	// Both minimums, not just MinConns: a floor the shared pool's DSN set would be a target one
	// connection cannot reach, which pgxpool re-attempts every health-check period.
	config.MinConns = 0
	config.MinIdleConns = 0
	// Not the caller's context: this pool outlives the dial that opened it, and pgxpool's own
	// background work would end with that context.
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open the listener connection pool: %w", err)
	}
	s.listen = opened
	return opened, nil
}

// Close releases every connection the store holds: the listener pool first, then the shared one.
// A pool nobody closes is a pool whose health-check goroutine runs for the life of the process,
// so a store that ever dialled a listener leaks one goroutine - and the Postgres connection a
// redial is holding - unless its listener pool goes with it. A later dial is refused with
// ErrClosed rather than opening a pool this Close can no longer reach, and a second Close is a
// no-op, for the caller whose own teardown and a test's both run.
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

// earlierTexts says which text the runner records as applied for an embedded file edited after it
// shipped (pgmigrate.RecordEarlierTexts). The broker's pre-merge check keeps the replaces rule
// alone (pgmigrate.ReplacesRule), which lets an edit change a statement, so the runner records a
// file's own text but where this names an earlier one whose statements it holds: 0063, whose
// #7055 edit changed comments alone, records its first text, which every release of it holds or
// names, so a release before that edit boots on a database this runner creates from empty.
var earlierTexts = pgmigrate.EarlierTexts{Versions: map[int]string{
	63: "a499b256c945f6414b8c4beb1d68945f1a515cb369639d45aa1aeed469296201", // oauth_refresh_tokens_redeemable
}}

// MigrationsDigest is the SHA-256, in hex, of the embedded migration files and the applied text
// each version records. It hashes the SHA-256 of each file's path, length and bytes in path order,
// a zero byte, then each version and its applied checksum in version order. The broker's storetest
// uses it to name its shared template, so a change to either the files or the recorded texts
// selects a different template on a server that outlives a test run.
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

// versionTable is the table this runner records each applied migration in.
const versionTable = "broker_schema_migrations"

// mixedMigrationLockKey serializes runners that can build an index outside a transaction. It is
// distinct from the transaction key used by older brokers: making an old runner wait in a
// transaction on the key a concurrent build holds can make the build wait for that runner's
// snapshot, producing a deadlock.
const mixedMigrationLockKey int64 = 8330002

// lockMixedMigrations polls like Dispatch's migration lock: a blocking advisory-lock statement
// retains a snapshot and can deadlock a concurrent index build that holds the key.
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

// migrate validates the set's names and identities, prepares the version table in a short
// transaction, then reconciles recorded identities before applying anything. LoadBuilt skips
// parsing concurrent statements, whose first libpg_query use costs about 1.7 s of CPU and 220 MiB
// of heap. Only when the table shows a concurrent migration is pending does Load parse the set
// before applying any migration; ExecNonTransactional parses the pending statement again before
// running it. Once recorded, ordinary boots do not pay the parser's initialization cost.
//
// Transactional-only runs keep one all-or-nothing migration transaction. In a mixed run, each
// contiguous transactional batch commits before the next concurrent statement, even on a fresh
// database. A concurrent statement commits before its separate version record. An earlier broker
// can serve beside these additive indexes. A failed concurrent build can leave an INVALID index;
// ExecNonTransactional drops that migration's own invalid index and rebuilds it on the next run.
//
// A mixed run holds its own session-level key across the run, so only one new runner can build
// and record an index. Each transaction also takes the older broker's transaction key. An old
// runner can therefore finish while the build runs, rather than wait with a snapshot the build
// needs. The transactional prefix has already committed, so the previous broker has no pending
// earlier migration to apply. After the build, the record transaction takes the old key and
// rechecks recorded identities before inserting the version. A failed record leaves a valid
// index that IF NOT EXISTS skips on retry. BeforeStep bounds reader-blocking waits by the run's
// budget; version-table preparation keeps its own retry and short transaction.
func (s *Store) migrate(ctx context.Context, fsys fs.FS) error {
	return s.migrateWith(ctx, fsys, pgmigrate.EarlierTexts{})
}

// loadMigrationSet reads the migrations and the earlier texts the runner records for them.
// MigrationsDigest uses the same set as Migrate so the template name reflects what boot records.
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

// migrateWith is migrate, recording as applied the earlier texts texts names (Migrate passes the
// embedded set's, earlierTexts).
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
	for pos := 0; ; {
		if err := run.BeforeStep("the transaction that applies the migrations not recorded in", versionTable); err != nil {
			return err
		}
		var fixes []pgmigrate.Fix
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

// lockAndPin takes the broker's migration lock in tx, a transaction-level advisory lock every
// broker boot takes, so concurrent boots serialize instead of racing on the version table, and
// then pins tx (locking.Pin): lock_timeout at locking's Timeout (pgmigrate.LockTimeout in
// production), statement_timeout at pgmigrate.MigrationStatementTimeout, the text settings, and
// session_authorization, role and search_path at the values that RESET gives them, so every later
// statement of tx waits for a lock at most that Timeout, runs at most MigrationStatementTimeout,
// and resolves broker_schema_migrations under those values, whatever session the pooled
// connection brings.
// Exec pins the transaction again after each migration's statements, so each later insert runs
// pinned too. The pin comes after the advisory lock and not before it, because lock_timeout bounds
// the wait for an advisory lock too: a pin before the lock would make a second broker process that
// starts while another one migrates give up after that Timeout, where it must wait its turn.
func lockAndPin(ctx context.Context, locking pgmigrate.Locking, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, int64(8330001)); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}
	if err := locking.Pin(ctx, tx); err != nil {
		return fmt.Errorf("pin the runner's settings: %w", err)
	}
	return nil
}

// CheckVersions reads what broker_schema_migrations records of each version against the
// migrations this binary embeds, and what the runner's next boot would do with each row
// (pgmigrate.CheckVersions), on one connection of the store's pool, which signs in as every pool
// connection does (an RDS IAM token from WithTokenMinter included). It reads in a read-only
// transaction it rolls back, and writes nothing.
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

// releaseMigrationConn gives conn back to the pool once migrate's transaction has ended, after it
// resets conn's session with pgmigrate.ResetSession, which says why a migration's connection needs
// the reset. A migration's own text can run a SET without LOCAL, and its stored code can call
// set_config(…, false). Either one stays on the session past the commit, so without the reset the
// pool's next caller would meet it. The reset runs DISCARD ALL, which also releases the session
// advisory lock a mixed run holds. If reset fails the connection is closed instead, releasing that
// lock with the session. The store's connection options, such as a search_path in the database
// URL, are the values that the reset gives back.
//
// The reset and the close run on a context that a cancelled ctx does not cancel, bounded by
// pgmigrate.LockTimeout on the wall clock whatever the Store's Locking holds. Neither is a lock
// wait, so the Locking's Timeout is not their bound, as pgmigrate bounds a lock holder's diagnosis
// by LockTimeout whatever the Locking's Timeout (diagnoseHolders): a test's shorter Timeout would
// only cut them short. Nor do they run on the Locking's Clock: their bound guards a transport that
// has failed, which no test waits out, and on a fake clock that a test never moves it would bound
// nothing, which is why pgmigrate's lock watch bounds the close of its own connection on the wall
// clock too. A connection that is already closed, as pgx closes one whose context was cancelled
// during a statement, goes back to the pool, which destroys it. A connection whose reset fails
// carries a session that is unknown, so it is taken out of the pool (Hijack) and closed, never
// given back. migrate's own answer does not change: the set has committed or rolled back already,
// and the closed connection reaches no later caller. So the failed reset is logged at WARN.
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
