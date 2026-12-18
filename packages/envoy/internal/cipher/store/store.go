// Package store owns the broker's Postgres pools and schema migrations.
// Serving boot applies transactional prefixes and the closed numbered set's concurrent files,
// and stops before any other pending non-transactional file; MigrateAll also builds those.
// Each concurrent build runs outside a transaction, without the serving boot's version-table lock.
// Both paths preserve pgmigrate's recorded identities and late-migration rules.
// LoadBuilt skips the PostgreSQL parser until a concurrent file the run builds is pending;
// Load then validates the whole set before the run applies anything.
// The broker's migrations run on PostgreSQL 16 and later; production runs PostgreSQL 18.
// Each migration connection is reset before it returns to the pool.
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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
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
	// mu guards the lazily opened listener and work pools, and closed.
	mu     sync.Mutex
	closed bool
	listen *pgxpool.Pool
	work   *pgxpool.Pool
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

// idleInTransactionTimeout is how long a backend may sit idle inside a transaction before
// PostgreSQL ends it: each pool connection's session default where the database URL sets none
// (Open), and the bound each audit source transaction sets for itself whatever the session holds
// (boundIdleSource). A live transaction is never idle that long.
const idleInTransactionTimeout = "30s"

// Open opens the pool databaseURL names, configured by opts, and pings it. A URL holding an "@"
// after its user part, where a password holding an "@" or a "/" leaves part of itself, is refused
// by DSNSetting alone before anything connects (pgdsn.Refusal), and every failure to parse, open
// or reach the database is named without the URL's password (pgdsn.ConnectError), since cipherd
// logs it. A URL that turns off pgx's statement description cache (description_cache_capacity=0)
// is refused before anything connects too: the audit projection's FETCH needs that cache
// (projectionFill.fetchRaw).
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
	// pgx refuses a cache-describe statement on a connection with no description cache. The
	// listener and work pools copy this configuration, so the check holds for every pool.
	if capacity := config.ConnConfig.DescriptionCacheCapacity; capacity < 1 {
		return nil, fmt.Errorf("%s cannot be used: it sets description_cache_capacity to %d, which turns off pgx's cache of"+
			" statement descriptions; the audit projection sends each FETCH from that cache in one round trip, which pgx"+
			" refuses without it; leave description_cache_capacity unset or set it above 0", DSNSetting, capacity)
	}
	// A URL override wins. Config copies for LISTEN, work and migration watches keep it.
	if _, set := config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"]; !set {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = idleInTransactionTimeout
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

// WorkPoolSize bounds WorkPool: four connections of its own, which never borrow request
// capacity. The grant-log route builds fewer pages than this at once (api.GrantLogPageBound,
// which Register holds to at most WorkPoolSize-1), so pages always leave the audit exporter a
// work connection.
const WorkPoolSize = 4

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

// ErrClosed is a connection or pool asked for after the store was closed.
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

// WorkPool returns the Store's one pool for work beside the requests: the audit exporter, an
// audit projection's fills, the audit facts backfill and the grant-log read. Its WorkPoolSize
// connections never borrow request capacity. Copying the request pool's configuration keeps its
// connection hooks, sign-in and session defaults.
func (s *Store) WorkPool(ctx context.Context) (*pgxpool.Pool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.work != nil {
		return s.work, nil
	}
	config := s.Pool.Config().Copy()
	config.MaxConns = WorkPoolSize
	config.MinConns = 0
	config.MinIdleConns = 0
	// The pool outlives the request that first asks for it, as listenerPool does.
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open the work connection pool: %w", err)
	}
	s.work = pool
	return pool, nil
}

// Close releases the listener and work pools, then the request pool.
// Later pool requests return ErrClosed; repeated Close calls are harmless.
func (s *Store) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	listen := s.listen
	work := s.work
	s.work = nil
	s.listen = nil
	s.mu.Unlock()
	if listen != nil {
		listen.Close()
	}
	if work != nil {
		work.Close()
	}
	s.Pool.Close()
}

func (s *Store) Migrate(ctx context.Context) error {
	return s.migrate(ctx, migrationFiles)
}

// MigrateAll applies every pending migration, including non-transactional index
// builds. It is the explicit migrate command's runner, not the serving boot's.
func (s *Store) MigrateAll(ctx context.Context) error {
	return s.migrateAll(ctx, migrationFiles)
}

// MigrationsDigest is the SHA-256, in hex, of every embedded migration file's path, length and
// bytes, in path order: the same set MigrateAll applies digests the same, and any
// edit to it moves the digest. storetest keys its migrated template by this digest.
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
	return hex.EncodeToString(h.Sum(nil)), nil
}

// versionTable is the table this runner records each applied migration in.
const versionTable = "broker_schema_migrations"

// migrate is the serving boot: it builds only the closed numbered set's concurrent files, and
// never applies a later file ahead of any other non-transactional file that remains pending.
func (s *Store) migrate(ctx context.Context, fsys fs.FS) error {
	migrations, err := pgmigrate.LoadBuilt(fsys, "migrations")
	if err != nil {
		return fmt.Errorf("migrations refused, none applied: %w", err)
	}
	pending, err := s.migrateServing(ctx, fsys, migrations)
	if err == nil && pending != nil {
		slog.Warn("broker: pending migrations require envoy-broker migrate; boot leaves this file and every later pending file unapplied",
			"migration", pending.Name)
	}
	return err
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
	if err := advisory.Xact(ctx, tx, advisory.Migrate()); err != nil {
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
// pool's next caller would meet it. The reset runs DISCARD ALL, which also releases the session's
// advisory locks. Serving boot's transaction class has already ended with its
// transaction. The explicit runner acknowledges each session-class unlock before
// calling this reset; an uncertain unlock instead discards the backend.
// The reset sets each setting back to its session default, and the store's connection options,
// such as a search_path in the database URL, are those defaults, so the connection keeps them.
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
	closeMigrationRunner(ctx, conn)
}
