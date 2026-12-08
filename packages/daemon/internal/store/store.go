// Package store owns the Legion daemon's Postgres: its connection pool, its
// forward-only schema, and the durable facts the daemon keeps there. These
// tables are the daemon's alone — it reads no other component's, and none reads
// these.
package store

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/migrationtime"
	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/tlsalert"
)

// migrateLock is the advisory lock two daemons migrating the same database take
// turns on. The number is arbitrary and fixed: only agreement matters.
const migrateLock int64 = 1208001

// pingAfterIdle is how long a connection sits idle in the pool before an acquire pings it, which
// is pgxpool's own default (pgx v5.13.0 pgxpool/pool.go:278-279). PoolConfig's ShouldPing keeps it
// for every acquire but a bounded one, whose BEGIN is the check (Pool.BeginTx).
const pingAfterIdle = time.Second

// sessionResetBound bounds each step that ends apply's hold on a migration's connection: the reset
// of the connection's session, and the close of a connection whose reset failed
// (releaseMigrationConn). Five seconds. Each step is one or two round trips to a server that has
// just answered. So the bound stops only a wait for a server that no longer answers, and a longer
// bound would only hold the boot.
const sessionResetBound = 5 * time.Second

// idleBoundParam is the PostgreSQL setting that ends a connection sitting inside an open
// transaction with no statement running, and idleBound the value this pool's connections carry
// (Open). It is set once, on the pool, because the invariant is the pool's and not any one call
// site's: no transaction of this daemon idles on purpose, so one setting enforces it and no
// caller can forget it. The measured failure it answers is INFRA-3169, where all 32 connections
// of the production pool sat `idle in transaction` and every claim write and state read timed
// out behind them.
//
// Thirty seconds, because inside a healthy transaction of this daemon the gap between two
// statements is the Go work between them — milliseconds in the state projection's per-issue loop
// — so the bound is three orders of magnitude above the gap it must never cut, and far below the
// hour a stalled connection would otherwise be held. It bounds the gap between statements and
// nothing else: a statement that runs long, a lock wait included, is a statement_timeout's to
// bound, and the state route sets that one on its own transaction (internal/api's stateRoute).
const (
	idleBoundParam = "idle_in_transaction_session_timeout"
	idleBound      = 30 * time.Second
)

// Store is the daemon's handle on its database. The pool is the guarded one (Pool): the pgx pool
// it wraps is this package's alone, so no caller can ask for a connection past the refusal a
// caller holding one gets (ErrNestedAcquire).
type Store struct {
	pool *Pool
	// roleHoldersQueued is PublishRoleHolders' wake, read at each claim write. It is nil until the
	// daemon turns the publication on, and while it is nil no claim write queues one.
	roleHoldersQueued atomic.Pointer[func(issue string)]
	// controllerPublish is nil unless the daemon can publish to Dispatch with its broker credential.
	controllerPublish atomic.Pointer[controllerPublication]
	// idleRecords is the record's half of the idle view (IdleRecords), which ReadIdleRecordsWith
	// sets. It is nil until the daemon wires the idle release, and while it is nil the view reads
	// none of it.
	idleRecords atomic.Pointer[IdleRecords]
	// leftSessionsQueued is ReleaseLeftSessionClaims' wake, read at each claim write. It is nil
	// until the daemon turns the release on, and while it is nil no claim write queues one.
	leftSessionsQueued atomic.Pointer[func(issue string)]
	// stateQueued is PublishState's switch, read at each claim write. It is nil until the daemon
	// turns the state events on, and while it is nil no claim write queues one.
	stateQueued atomic.Pointer[statePublication]
	// workerClaim reads the claim that works a role's step, the one rule the cancel and the arm of
	// a role's backstop read to act on the step's worker alone (WorkerClaimReader). It is nil until
	// the daemon hands it in (ReadWorkerClaimWith), and while it is nil a role's worker reads as its
	// own claim.
	workerClaim atomic.Pointer[WorkerClaimReader]
}

// Open connects to dsn and waits for the server to answer, so a daemon that
// gets a Store has a database and one that does not is told where it failed.
// Its pool is PoolConfig's, so every connection runs the store's text rule, and a dsn whose exec
// mode the rule cannot run in is refused here, before any connection is opened.
// Every connection of the pool carries the idle bound (idleBound) unless dsn names a value of
// its own, so a deployment can raise or lower it without a release.
//
// "Names a value of its own" is what pgx reads out of the DSN: pgconn.ParseConfig puts every key
// it does not know itself — pool_max_conns and the rest of pgxpool's own keys aside, which
// pgxpool.ParseConfig takes out — into Config.RuntimeParams under that key, so a DSN written
// `?idle_in_transaction_session_timeout=5s` arrives here as that entry and is kept. A value
// written as `options=-c%20idle_in_transaction_session_timeout%3D5s` does not: pgx parses no
// `options` string, so it arrives as one RuntimeParams entry under `options` and this check does
// not see it. Such a DSN gets the daemon's value set beside it in the startup packet, and the
// startup parameter is what the server ends up running with (measured on PostgreSQL 18.6,
// 2026-11-12). A deployment that wants another value writes it as its own DSN key.
func Open(ctx context.Context, dsn string) (*Store, error) {
	return open(ctx, dsn, nil)
}

// OpenConfiguredForTest is Open with configure's change to the configuration Open builds, made
// after the store's own settings (PoolConfig's and the idle bound) and before the pool opens, and
// so before its first acquire, the one of Open's own ping included; with a nil configure it is
// Open. No deployment calls it. The copies of a set-and-unset scenario
// (packages/envoy/testdbcost/setunset) open the stores their helpers compare with it
// (testpg.CopyPolicy), so their pools ping on every acquire in both copies alike.
func OpenConfiguredForTest(ctx context.Context, dsn string, configure func(*pgxpool.Config)) (*Store, error) {
	return open(ctx, dsn, configure)
}

// open is Open, with configure, where it is not nil, run on the configuration once the store's own
// settings are made and before the pool opens (OpenConfiguredForTest). Open passes nil.
func open(ctx context.Context, dsn string, configure func(*pgxpool.Config)) (*Store, error) {
	config, err := PoolConfig(dsn)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, dsn, err)
	}
	if _, named := config.ConnConfig.RuntimeParams[idleBoundParam]; !named {
		// Milliseconds with no unit, which is the unit this setting counts in: the one spelling
		// the server reads the same whatever its own unit display is.
		config.ConnConfig.RuntimeParams[idleBoundParam] = strconv.FormatInt(idleBound.Milliseconds(), 10)
	}
	if configure != nil {
		configure(config)
	}
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, dsn, err)
	}
	pool := NewPool(raw)
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, pgdsn.ConnectError(DSNSetting, dsn, err)
	}
	return &Store{pool: pool}, nil
}

// PoolConfig is dsn as pgxpool parses it, with the store's codec rule on every connection the pool
// opens (registerStorableCodecs, its AfterConnect). Open builds the daemon's pool with it, and a
// test that builds a pool of its own does too (testpg.ClonePool), so what the test writes passes
// the rule the daemon's writes pass.
//
// It gives a bounded transaction's connection the bounds BoundAfterAcquire states. A dial such a
// transaction waits for runs under the transaction's write bound: BeforeConnect lowers the connect
// timeout pgxpool gives every dial (two minutes where dsn names none) to it, reading the bound
// from the dial's context, which keeps the values of the acquiring one (puddle's constructor
// context). And it pings no connection a bounded transaction is handed: that transaction's BEGIN,
// under its write bound, is the check, and Pool.BeginTx replaces a connection the BEGIN finds the
// server closed, as the ping would. Without these a database that stops answering in the middle of
// a dial or a ping held such a transaction for the whole of its wait in the pool's queue. Every
// other connection keeps pgxpool's own dial timeout and its ping after pingAfterIdle.
//
// It refuses a dsn whose default_query_exec_mode is exec or simple_protocol. The codec rule picks
// the text rule or the JSON rule by the type of each parameter, and pgx learns that type from the
// server only in the three other modes: cache_statement (pgx's default), cache_describe and
// describe_exec. In exec and simple_protocol pgx encodes each argument with no parameter type, so
// a jsonb argument would get the text rule and keep a \u0000 escape the server refuses. A daemon
// that cannot keep the rule does not start.
func PoolConfig(dsn string) (*pgxpool.Config, error) {
	return poolConfig(dsn, nil)
}

// PoolConfigConfiguredForTest is PoolConfig with configure's change made after the store's own
// settings, its ShouldPing included, and before any pool opens from it; with a nil configure it is
// PoolConfig. No deployment calls it. A set-and-unset copy builds its pools with it
// (testpg.ClonePool), so they ping on every acquire, a bounded one included.
func PoolConfigConfiguredForTest(dsn string, configure func(*pgxpool.Config)) (*pgxpool.Config, error) {
	return poolConfig(dsn, configure)
}

// poolConfig is PoolConfig, with configure, where it is not nil, run on the configuration once the
// store's own settings are made (PoolConfigConfiguredForTest). PoolConfig passes nil.
func poolConfig(dsn string, configure func(*pgxpool.Config)) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	var mode string
	switch config.ConnConfig.DefaultQueryExecMode {
	case pgx.QueryExecModeExec:
		mode = "exec"
	case pgx.QueryExecModeSimpleProtocol:
		mode = "simple_protocol"
	default:
		config.AfterConnect = registerStorableCodecs
		config.BeforeConnect = func(ctx context.Context, connConfig *pgx.ConnConfig) error {
			if bound := afterAcquireOf(ctx); bound != nil && bound.write < connConfig.ConnectTimeout {
				connConfig.ConnectTimeout = bound.write
			}
			return nil
		}
		config.ShouldPing = func(ctx context.Context, params pgxpool.ShouldPingParams) bool {
			return afterAcquireOf(ctx) == nil && params.IdleDuration > pingAfterIdle
		}
		if configure != nil {
			configure(config)
		}
		return config, nil
	}
	return nil, fmt.Errorf("default_query_exec_mode=%s is refused: the store's text rule needs the type "+
		"of each parameter, which pgx learns from the server only in cache_statement, cache_describe "+
		"and describe_exec", mode)
}

// DSNSetting names the setting the daemon's own DSN comes from, as Open's refusal of a DSN pgx
// cannot parse names it (pgdsn.ConnectError).
const DSNSetting = "postgres_dsn (or LEGION_POSTGRES_DSN)"

// OpenRetryable reports whether err, an error Open returned, is one the next attempt to open the
// store can clear: the database gave no answer, or it answered with a code that tells the client
// to try again later (dispatch://INFRA-2597/spec R3). It reads the error's types from a closed
// list, in this order, and never its text:
//
//   - A *pgconn.PgError anywhere in the chain — inside the *pgconn.ConnectError pgx wraps a refused
//     connection in, and inside pgdsn.ConnectError's error — is the server's answer. A code of
//     class 08 (connection exception) can clear, and so can 53300 (too many connections), 57P01
//     (admin shutdown), 57P02 (crash shutdown) and 57P03 (cannot connect now). Every other code
//     is an answer the next attempt gets again: a refused password (28P01), a connection
//     pg_hba.conf does not admit (28000), a database that does not exist (3D000).
//   - A *pgconn.ParseConfigError is a DSN pgx cannot read, which no attempt changes.
//   - A TLS failure is not tried again: a certificate the client cannot verify, a peer that does
//     not answer in TLS (tls.RecordHeaderError), and a TLS alert, on the handshake or on a later
//     record, one the server sent or one the client sent itself (tlsalert.In, which reads the
//     *net.OpError crypto/tls returns an alert as by its Op). Through pgx v5.13.0 on Open's path,
//     a server that demands a client certificate and one that speaks only TLS 1.1 each gave a
//     "remote error", and a handshake message of a type TLS does not define gave a "local error".
//     It is read before the network types because an alert arrives as a *net.OpError, and
//     because one error carries the failure at each address pgx tried: with sslmode=verify-full
//     at localhost, the certificate refused at 127.0.0.1 came beside a *net.OpError for the dial
//     to ::1.
//   - A *net.OpError that is no alert (a refused connection, a reset), a *net.DNSError (a host
//     name that does not resolve), io.EOF and io.ErrUnexpectedEOF (a connection closed before an
//     answer), and a timeout — context.DeadlineExceeded, or an error pgconn.Timeout reads as one —
//     are no answer, and can clear. context.DeadlineExceeded is the attempt's own deadline:
//     through Ping, pgxpool's Acquire returns the plain context error when the deadline passes
//     before the connection answers, which pgconn.Timeout does not read.
//
// Every other error cannot clear, a stop of the caller (context.Canceled) among them. The rule
// supervise.SortClaimWriteFailure reads a claim write by is not this one: it owes every
// *pgconn.ConnectError whatever the server answered, which here would try a refused password ten
// times.
func OpenRetryable(err error) bool {
	var answer *pgconn.PgError
	if errors.As(err, &answer) {
		switch answer.Code {
		case "53300", "57P01", "57P02", "57P03":
			return true
		}
		return strings.HasPrefix(answer.Code, "08")
	}
	var unparsed *pgconn.ParseConfigError
	if errors.As(err, &unparsed) {
		return false
	}
	var (
		unverified *tls.CertificateVerificationError
		authority  x509.UnknownAuthorityError
		hostname   x509.HostnameError
		invalid    x509.CertificateInvalidError
		header     tls.RecordHeaderError
	)
	if errors.As(err, &unverified) || errors.As(err, &authority) || errors.As(err, &hostname) ||
		errors.As(err, &invalid) || errors.As(err, &header) || tlsalert.In(err) {
		return false
	}
	var (
		network *net.OpError
		lookup  *net.DNSError
	)
	return errors.As(err, &network) || errors.As(err, &lookup) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err)
}

// Close releases the pool's connections.
func (s *Store) Close() {
	s.pool.Close()
}

// Pool exposes the caller-owned transaction source to components, such as workflow intake, that
// must make their whole operation atomic rather than asking Store to wrap a callback. What it
// hands out is the guarded pool, so a component that asks it for a second connection while it
// holds one is refused at the call that asked (ErrNestedAcquire) instead of waiting for a
// connection only it can give back.
func (s *Store) Pool() *Pool {
	return s.pool
}

// Migrate applies every embedded migration this database has not recorded, in
// version order, and reports how many it applied. A migration and its
// schema_version row commit together, so a half-applied schema is not a state
// the daemon can boot into.
func (s *Store) Migrate(ctx context.Context) (int, error) {
	all, err := migrations.All()
	if err != nil {
		return 0, err
	}
	return s.migrate(ctx, all)
}

// migrate is Migrate over a given set of migrations, so a test can take a database through the
// same read, transactions, lock and version rows with a set it crafts — a migration merged out of
// order, say — rather than only the set the binary embeds.
//
// It reads every version schema_version records once, in one read-only transaction
// (recordedVersions), and calls apply only for a migration that read does not show. A boot of a
// database that records every migration therefore opens that one transaction and none for any
// migration. An apply for each migration would spend a connection, a transaction, the lock and a
// session reset on each of them, and under load that spends the boot's 30 s budget
// (internal/daemon's bootTimeout) before the boot answers. The read is part of the boot, so a row
// that an operator deleted by hand before the boot, as a migration's way back does to re-arm it
// (20261111225552_phase_entry.up.sql), reads as missing, and its migration is applied.
// A migration the read shows missing still goes through apply, which takes the lock and checks
// the version inside its own transaction: when two daemons boot beside each other and both read a
// migration as missing, the one that takes the lock second finds the version recorded, so no
// migration is applied twice.
func (s *Store) migrate(ctx context.Context, all []migrations.Migration) (int, error) {
	recorded, err := ReadOnly(ctx, s.pool, "read schema_version", recordedVersions)
	if err != nil {
		return 0, err
	}
	applied := 0
	for _, migration := range all {
		if recorded[migration.Version] {
			continue
		}
		ran, err := s.apply(ctx, migration)
		if err != nil {
			return applied, fmt.Errorf("apply migration %s: %w", migration.Name, err)
		}
		if ran {
			applied++
		}
	}
	return applied, nil
}

// recordedVersions is every version schema_version records: the set migrate reads once, before
// it applies anything. A database without the schema_version table records none: migration 1 is
// what creates it. The cast holds the result at bigint whichever type the column has, as
// schemaVersion's does, so a connection that read the versions before a timestamped migration
// widened the column is not left with a cached plan whose result type changed.
func recordedVersions(ctx context.Context, tx pgx.Tx) (map[int]bool, error) {
	exists, err := schemaVersionExists(ctx, tx)
	if err != nil || !exists {
		return nil, err
	}
	rows, err := tx.Query(ctx, "select version::bigint from schema_version")
	if err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	recorded := map[int]bool{}
	var version int
	if _, err := pgx.ForEachRow(rows, []any{&version}, func() error {
		recorded[version] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	return recorded, nil
}

// SchemaVersion is the highest migration version this database has recorded —
// one of the numbered migrations, or the 14-digit UTC timestamp of a migration
// added since — and 0 for a database no daemon has migrated yet.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	return ReadOnly(ctx, s.pool, "read schema_version", schemaVersion)
}

// SchemaVersionTx reads the schema version through the caller's transaction.
func (s *Store) SchemaVersionTx(ctx context.Context, tx pgx.Tx) (int, error) {
	return schemaVersion(ctx, tx)
}

func schemaVersion(ctx context.Context, tx pgx.Tx) (int, error) {
	recorded, err := schemaVersionExists(ctx, tx)
	if err != nil {
		return 0, err
	}
	if !recorded {
		return 0, nil
	}
	// The cast holds this statement's result at bigint whichever type the column
	// has, so a connection that read the version before a timestamped migration
	// widened it is not left with a cached plan whose result type changed.
	var version int
	if err := tx.QueryRow(ctx, "select coalesce(max(version), 0)::bigint from schema_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema_version: %w", err)
	}
	return version, nil
}

// RecordBoot writes the row that says this daemon started and returns its id: the
// boot of a daemon without the workflow, which records it once it is ready. The
// daemon holds the id for the life of the process and stamps it on the way out
// (StopBoot), as it stamps a boot RecordWorkflowBoot recorded on each return
// after that record; a row with no stopped_at is a boot that never shut down.
// It writes no row of design_gate_verdict_boots: a daemon without the workflow
// runs no reset of its project's design gates, so the next boot with the
// workflow reads this one as it reads an earlier release's boot, and resets.
func (s *Store) RecordBoot(ctx context.Context, project string, at time.Time) (int64, error) {
	var id int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = insertBoot(ctx, tx, project, at)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("record the boot of %s: %w", project, err)
	}
	return id, nil
}

// RecordWorkflowBoot writes the boot of a daemon with the workflow, which
// records it before it applies any fact (the daemon's openWorkflow), and returns
// its id, as RecordBoot does. reset runs first in the transaction: the boot's
// reset after an earlier release's boot (record.ResetGatesAfterEarlierRelease),
// which reads the newest daemon_boot row of the project before this boot's, and
// whose writes commit with the boot or not at all. Then the transaction writes
// the boot's daemon_boot row and its row of design_gate_verdict_boots, the
// marker, which says the boot ran that reset. So a daemon_boot row with no
// marker is a boot that ran none: an earlier release's, which knows nothing of
// the hash gate's columns, or a boot of this release without the workflow
// (RecordBoot).
func (s *Store) RecordWorkflowBoot(ctx context.Context, project string, at time.Time, reset func(context.Context, pgx.Tx) error) (int64, error) {
	var id int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := reset(ctx, tx); err != nil {
			return err
		}
		var err error
		if id, err = insertBoot(ctx, tx, project, at); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "insert into design_gate_verdict_boots (boot) values ($1)", id)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("record the boot of %s: %w", project, err)
	}
	return id, nil
}

// insertBoot writes the daemon_boot row of a boot of project that started at at,
// in tx, and returns its id.
func insertBoot(ctx context.Context, tx pgx.Tx, project string, at time.Time) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, "insert into daemon_boot (project, started_at) values ($1, $2) returning id", project, at).Scan(&id)
	return id, err
}

// StopBoot stamps the end of one boot. An id no row carries is refused rather
// than ignored: the caller is stamping a boot that was never recorded.
func (s *Store) StopBoot(ctx context.Context, id int64, at time.Time) error {
	var found bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "update daemon_boot set stopped_at = $2 where id = $1", id, at)
		found = tag.RowsAffected() != 0
		return err
	})
	if err != nil {
		return fmt.Errorf("stop boot %d: %w", id, err)
	}
	if !found {
		return fmt.Errorf("stop boot %d: no boot has that id", id)
	}
	return nil
}

// Boots counts a project's recorded boots and reads the earliest start among
// them — the two durable facts a restart is proved by. A project that never
// booted reads 0 and the zero time.
func (s *Store) Boots(ctx context.Context, project string) (int, time.Time, error) {
	type counted struct {
		count int
		first time.Time
	}
	read, err := ReadOnly(ctx, s.pool, "read the boots of "+project, func(ctx context.Context, tx pgx.Tx) (counted, error) {
		count, first, err := boots(ctx, tx, project)
		return counted{count: count, first: first}, err
	})
	return read.count, read.first, err
}

// BootsTx reads boot history through the caller's transaction.
func (s *Store) BootsTx(ctx context.Context, tx pgx.Tx, project string) (int, time.Time, error) {
	return boots(ctx, tx, project)
}

func boots(ctx context.Context, tx pgx.Tx, project string) (int, time.Time, error) {
	var count int
	var firstBootAt *time.Time
	err := tx.QueryRow(ctx,
		"select count(*), min(started_at) from daemon_boot where project = $1", project,
	).Scan(&count, &firstBootAt)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read the boots of %s: %w", project, err)
	}
	if firstBootAt == nil {
		return count, time.Time{}, nil
	}
	return count, *firstBootAt, nil
}

// apply runs one migration unless the database already records it, and reports
// whether it ran. The check, the migration and the record share a transaction,
// and the advisory lock is held to its end.
//
// The transaction runs on a connection that apply takes for itself (Pool.acquire), not through Tx,
// because apply resets the connection's session before the connection returns to the pool.
// releaseMigrationConn says why, and what a failed reset changes.
//
// apply is the store's Report point: a migration it takes on, past the check that finds it
// unrecorded, it reports to migrationtime once its transaction has ended, whether the transaction
// committed or failed (reportMigration): how long it took from the transaction's begin, and
// whether it failed. Migrate, migrate and every test that applies migrations through the store
// reach it, so each migration the store applies is reported once whoever applies it, and one the
// database already records is not reported at all.
func (s *Store) apply(ctx context.Context, migration migrations.Migration) (bool, error) {
	conn, unmark, err := s.pool.acquire(ctx)
	if err != nil {
		return false, err
	}
	// The mark clears only after the connection is back in the pool or closed, so the guard
	// refuses this caller a second connection for as long as it holds this one.
	defer func() {
		releaseMigrationConn(ctx, conn, migration.Name)
		unmark()
	}()
	ran, applying := false, false
	start := time.Now()
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", migrateLock); err != nil {
			return fmt.Errorf("lock the schema: %w", err)
		}
		recorded, err := versionRecorded(ctx, tx, migration.Version)
		if err != nil {
			return err
		}
		if recorded {
			return nil
		}
		applying = true
		if _, err := tx.Exec(ctx, migration.SQL); err != nil {
			return err
		}
		if migration.Version > math.MaxInt32 {
			if err := widenSchemaVersion(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version); err != nil {
			return fmt.Errorf("record version %d: %w", migration.Version, err)
		}
		ran = true
		return nil
	})
	if applying {
		reportMigration(conn, migration, start, err)
	}
	if err != nil {
		return false, err
	}
	return ran, nil
}

// reportMigration reports one migration that conn applied, from start until now, to the
// migrationtime observer: the database conn's configuration names, the migration's version and
// name, and whether err says it failed. Where no observer is set, as in every production process,
// it returns before it reads anything, so apply pays one atomic load and allocates nothing
// (TestReportingAMigrationWithNoObserverAllocatesNothing); the configuration is read only for an
// observer, since pgx answers conn.Conn().Config() with a copy of it. It sends no statement.
func reportMigration(conn *pgxpool.Conn, migration migrations.Migration, start time.Time, err error) {
	if !migrationtime.Observed() {
		return
	}
	migrationtime.Report(migrationtime.Run{
		Database: conn.Conn().Config().Database, Version: int64(migration.Version), Name: migration.Name,
		Start: start, Seconds: time.Since(start).Seconds(), Failed: err != nil,
	})
}

// releaseMigrationConn returns conn to the pool once apply's transaction has ended, and it resets
// conn's session first. A migration's own text can run a SET without LOCAL, and its stored code
// can call set_config(..., false). Either one stays on the session after the commit. Without the
// reset, the pool's next caller would meet it. A statement_timeout would cancel its queries, or a
// search_path would resolve its names to another schema's tables. No migration of the daemon does
// either today. The reset protects the pool's next caller from a later migration that does.
//
// The reset runs DISCARD ALL and then pgx's DeallocateAll. DISCARD ALL gives each setting its
// reset value, ends a SET ROLE, and drops temporary tables and the server's prepared statements.
// It also releases the session's advisory locks. apply's lock is a transaction lock
// (pg_advisory_xact_lock), which the commit or the rollback has already released, so no unlock
// has to run before the reset. pgx caches prepared statements on each connection. After DISCARD
// ALL, pgx would still name statements that the server has dropped, and the next cached query
// would fail with SQLSTATE 26000. DeallocateAll empties pgx's caches, so that query prepares
// again.
//
// The reset keeps the idle bound. Open gives idleBoundParam to each connection as a startup
// parameter (RuntimeParams). DISCARD ALL gives such a setting the value of its startup parameter,
// not the server's default. Measured on PostgreSQL 18.6, whose default there was 0: a connection
// opened with 30000 as that startup parameter read 30s. After a session SET of 0 it read 0, and
// after DISCARD ALL it read 30s again.
//
// The reset and the close run on contexts that a cancelled ctx does not cancel, each bounded by
// sessionResetBound. A connection that pgx has already closed returns to the pool, which destroys
// it. pgx closes a connection whose statement a cancelled ctx interrupted, or whose rollback
// failed. A connection whose reset fails carries a session that nobody knows, so
// releaseMigrationConn removes it from the pool (Hijack) and closes it. It never returns to the
// pool. The failed reset does not change apply's answer: the migration has already committed or
// rolled back, and no later caller meets the closed connection. So releaseMigrationConn logs the
// failure at WARN with the migration's name, and apply returns what its transaction returned, a
// migration's error included.
func releaseMigrationConn(ctx context.Context, conn *pgxpool.Conn, migration string) {
	if conn.Conn().IsClosed() {
		conn.Release()
		return
	}
	resetCtx, cancelReset := context.WithTimeout(context.WithoutCancel(ctx), sessionResetBound)
	defer cancelReset()
	_, err := conn.Exec(resetCtx, "discard all")
	if err == nil {
		err = conn.Conn().DeallocateAll(resetCtx)
	}
	if err == nil {
		conn.Release()
		return
	}
	slog.Warn("legion: the session reset of a migration's connection failed, so the connection is closed and not returned to the pool",
		"migration", migration, "error", err)
	closeHijacked(ctx, conn)
}

// closeHijacked removes conn from the pool (Hijack) and closes it, on a context that a cancelled
// ctx does not cancel, bounded by sessionResetBound: the server ends the session the connection
// held, and the connection never returns to the pool.
func closeHijacked(ctx context.Context, conn *pgxpool.Conn) {
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionResetBound)
	defer cancel()
	_ = conn.Hijack().Close(closeCtx)
}

// widenSchemaVersion makes schema_version.version a bigint when it is still the
// integer 0001_init created: a 14-digit timestamp version is past int4's
// 2147483647, so the first such migration a database takes widens the column in
// its own transaction, before its row goes in. A column already widened is left
// alone, so this runs once however many timestamped migrations follow, and a
// database that has yet to create the table (migration 1 is what creates it)
// has nothing to widen.
func widenSchemaVersion(ctx context.Context, tx pgx.Tx) error {
	var dataType string
	err := tx.QueryRow(ctx, `select data_type from information_schema.columns
		where table_schema = current_schema() and table_name = 'schema_version' and column_name = 'version'`).Scan(&dataType)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the type of schema_version.version: %w", err)
	}
	if dataType != "integer" {
		return nil
	}
	if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
		return fmt.Errorf("widen schema_version.version to bigint: %w", err)
	}
	return nil
}

// versionRecorded answers whether this database has already taken a migration.
// A database without the schema_version table has taken none: migration 1 is
// what creates it. The parameter is a bigint whatever the column still is: a
// 14-digit version has to reach the comparison to answer that it was never
// applied, which is what makes the widening below it run.
func versionRecorded(ctx context.Context, tx pgx.Tx, version int) (bool, error) {
	exists, err := schemaVersionExists(ctx, tx)
	if err != nil || !exists {
		return false, err
	}
	var recorded bool
	if err := tx.QueryRow(ctx,
		"select exists (select 1 from schema_version where version = $1::bigint)", version,
	).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read schema_version: %w", err)
	}
	return recorded, nil
}

func schemaVersionExists(ctx context.Context, tx pgx.Tx) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx, "select to_regclass('schema_version') is not null").Scan(&exists); err != nil {
		return false, fmt.Errorf("look for schema_version: %w", err)
	}
	return exists, nil
}
