// Package logindb is the database of the login at the NATS hub: the writer hold of
// internal/cipher/natshold, the mail paths of internal/cipher/sessionpath, the lists of projects of
// internal/cipher/sessionlist and the key of the connections' labels. A stack names it with
// BROKER_NATS_LOGIN_DATABASE_URL, and without that its tables stand in the broker's own database.
//
// The login leaves the broker in a later release, so no statement reads a table of both: each table
// here has to work where the broker's own tables are not.
package logindb

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

const versionTable = "nats_login_schema_migrations"

//go:embed all:migrations
var migrationFiles embed.FS

var migrations = store.MigrationSet{Files: migrationFiles, Table: versionTable, OneQuery: true}

// Migrations is the list that the login's database records, apart from the broker's own list also
// where both stand in one database. Each of them is one short query: a sign-in at a running copy waits
// while it runs (pgmigrate.Locking.ExecOneQuery).
func Migrations() store.MigrationSet { return migrations }

// Database is the login's tables, which stand in Schema of the database behind Pool. Its methods know
// the login's list of migrations alone, never the broker's.
type Database struct {
	Pool   *pgxpool.Pool
	Schema string

	store      *store.Store
	migrations store.MigrationSet
	apart      bool

	mu    sync.Mutex
	pools []preparedPool
}

type preparedPool struct {
	*pgxpool.Pool
	use   string
	ready func(context.Context, *pgx.Conn) error
}

// In is the login's tables in schema of st, a database that is open already and that Close leaves open.
func In(st *store.Store, schema string) *Database {
	return &Database{Pool: st.Pool, Schema: schema, store: st, migrations: Migrations()}
}

// MigrationDue says whether Migrate has something to do, and fails as Migrate would where this release refuses
// what the database records. It waits for no lock of a broker that is migrating.
func (d *Database) MigrationDue(ctx context.Context) (bool, error) {
	migrations, err := pgmigrate.LoadBuilt(d.migrations.Files, "migrations")
	if err != nil {
		return false, fmt.Errorf("the migrations of the NATS login: %w", err)
	}
	recorded, err := pgmigrate.ReadRecorded(ctx, d.Pool, versionTable)
	if err != nil {
		return false, fmt.Errorf("read which tables of the NATS login are made: %w", err)
	}
	check := pgmigrate.CheckRecorded(migrations, recorded)
	if len(check.Refusals) > 0 {
		return false, fmt.Errorf("migrate the tables of the NATS login: %w", pgmigrate.Labelled(versionTable, errors.Join(check.Refusals...)))
	}
	return len(check.Pending)+len(check.Backfills) > 0, nil
}

// Migrate makes the login's tables, and takes the ones that are there as they are. Each migration is
// made whole or not at all, and none holds up a sign-in at another copy for longer than its own query
// takes. Where another copy has made one first, Migrate goes on with the next.
func (d *Database) Migrate(ctx context.Context) error {
	if err := d.store.MigrateSet(ctx, d.migrations); err != nil {
		return fmt.Errorf("migrate the tables of the NATS login: %w", err)
	}
	return nil
}

// Answers fails where the database gives no answer over a new connection.
func (d *Database) Answers(ctx context.Context) error {
	conn, err := d.store.ConnectApart(ctx)
	if err != nil {
		return fmt.Errorf("ask the database of the NATS login for an answer: %w", err)
	}
	_ = conn.Close(ctx)
	return nil
}

// CheckVersions reads what the login's database records against this release's list, and writes nothing.
func (d *Database) CheckVersions(ctx context.Context) (*pgmigrate.VersionCheck, error) {
	return d.store.CheckSetVersions(ctx, d.migrations)
}

// LabelKey reads the key of the connections' labels. Its error wraps pgx.ErrNoRows where the key's row
// is missing.
func (d *Database) LabelKey(ctx context.Context) ([]byte, error) {
	var key []byte
	if err := d.Pool.QueryRow(ctx, `select key from `+pgx.Identifier{d.Schema, "connection_label_key"}.Sanitize()).Scan(&key); err != nil {
		return nil, fmt.Errorf("read the key of the connections' labels: %w", err)
	}
	return key, nil
}

const (
	openingLimit   = 5 * time.Second
	readyingLimit  = 5 * time.Second
	preparingLimit = 5 * time.Second
	// answerLimit leaves the time within preparingLimit to open a connection in the place of one without an answer.
	answerLimit = 2 * time.Second
)

// OpenPool opens a pool of size connections of its own to d for use, and does not wait for them. The pool
// opens them all at once and keeps them, since a login that waits for a new one can run out of its time
// where the database stands far away. Their ages are spread, so that they do not all end together. One that is
// not open within openingLimit gives its place up, which serves no login until then, unless the URL sets a
// connect_timeout.
//
// A login that takes a connection nobody used for a second does not wait for a ping of it, as it would in
// pgxpool: that is one more trip. The pool looks for the end of the connection without a question to the
// server, and leaves only one that has ended.
//
// PostgreSQL can keep a plan from the time when a table was nearly empty, which would read all of it at each
// login once it is full. So the connections run with enable_seqscan off, and every statement on the pool needs
// a fitting index: without one PostgreSQL still reads the whole table, and gives no error. It can also read
// all of another index, where that one has the order that the statement asks for.
//
// The pool calls ready on each new connection, for the statements that a login makes on it. One that the
// database refuses something there stays in the pool, since the tables may be missing still, and
// PreparePools calls ready on it again. One that gives no answer leaves the pool.
func (d *Database) OpenPool(use string, size int, ready func(context.Context, *pgx.Conn) error) (*pgxpool.Pool, error) {
	config := d.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = int32(size), int32(size), 0
	config.MaxConnLifetimeJitter = max(config.MaxConnLifetimeJitter, config.MaxConnLifetime)
	pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "enable_seqscan", "off")
	config.ShouldPing = func(_ context.Context, params pgxpool.ShouldPingParams) bool {
		return params.IdleDuration > time.Second && params.Conn.PgConn().CheckConn() != nil
	}
	leaveDeadConnections(config)
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		readying, cancel := context.WithTimeout(ctx, readyingLimit)
		defer cancel()
		if err := ready(readying, conn); err != nil && conn.IsClosed() {
			return err
		}
		return nil
	}
	if config.ConnConfig.ConnectTimeout <= 0 {
		config.ConnConfig.ConnectTimeout = openingLimit
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open the connection pool of %s: %w", use, err)
	}
	d.pools = append(d.pools, preparedPool{Pool: pool, use: use, ready: ready})
	return pool, nil
}

// PreparePools prepares the statements of a login on every connection of the pools of OpenPool, since the
// database refused them on each that opened before the tables were made. Call it once the tables are made
// and before the first login. It knows only the pools that are open when it is called. It holds all
// connections of a pool at once, so that it also waits for one that is just opening, and gives them back once
// that pool is through, whatever another one still waits for. Where a connection gives no answer, since it went
// silent while the tables were made, it waits for the one that the pool opens in its place. It ends within
// preparingLimit. A connection that it could not get or prepare by then keeps the statements that it has,
// which it logs: the first login on it takes the trips more, and can run out of its time.
func (d *Database) PreparePools(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, preparingLimit)
	defer cancel()
	d.mu.Lock()
	pools := slices.Clone(d.pools)
	d.mu.Unlock()
	var preparing sync.WaitGroup
	for _, pool := range pools {
		preparing.Go(func() { pool.prepareAll(ctx) })
	}
	preparing.Wait()
}

func (p preparedPool) prepareAll(ctx context.Context) {
	taken := make([]*pgxpool.Conn, p.Config().MaxConns)
	left := make([]error, len(taken))
	var preparing sync.WaitGroup
	for i := range taken {
		preparing.Go(func() { taken[i], left[i] = p.takePrepared(ctx) })
	}
	preparing.Wait()
	for _, conn := range taken {
		if conn != nil {
			conn.Release()
		}
	}
	if left = slices.DeleteFunc(left, func(err error) bool { return err == nil }); len(left) > 0 {
		slog.Warn("the NATS login's database: connections without the statements of a login", "pool", p.use, "connections", len(left), "error", left[0])
	}
}

func (p preparedPool) takePrepared(ctx context.Context) (*pgxpool.Conn, error) {
	for {
		conn, err := p.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		answering, cancel := context.WithTimeout(ctx, answerLimit)
		err = p.ready(answering, conn.Conn())
		if err == nil {
			// pgx asks the server nothing about a statement that the connection has prepared before.
			err = conn.Ping(answering)
		}
		cancel()
		if err == nil || ctx.Err() != nil || !conn.Conn().IsClosed() {
			return conn, err
		}
		conn.Release()
	}
}

const (
	dialLimit       = 2 * time.Second
	unansweredLimit = 25 * time.Second
)

// leaveDeadConnections has a pool find out that a connection is dead, and give up its place.
//
// The other machine's kernel answers the keepalive also while a long statement runs, so a connection that
// leaves it unanswered for unansweredLimit is dead, however long its statement may take. Linux asks nothing
// while data that it sent has no acknowledgement yet, so endUnacknowledged ends that wait after the same
// time. Where a proxy stands on this machine, both reach the proxy alone.
//
// The limit of the dial also holds for pgx's request to cancel a statement. pgx sends it to the address of
// the dead connection, where after a failover nobody may answer, and the pool waits for it.
func leaveDeadConnections(config *pgxpool.Config) {
	config.BeforeClose = store.CloseUnanswered
	dialer := &net.Dialer{
		Timeout:         dialLimit,
		Control:         endUnacknowledged,
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 10 * time.Second, Interval: 5 * time.Second, Count: 3},
	}
	config.ConnConfig.DialFunc = dialer.DialContext
}

// Apart says whether the tables stand in a database of their own, which Open opened.
func (d *Database) Apart() bool { return d.apart }

// Close closes the database where it stands apart. Whoever opened the one of In closes that.
func (d *Database) Close() {
	if d.apart {
		d.store.Close()
	}
}

const defaultSchema = "public"

// Open answers the database at databaseURL without a connection to it, so that the broker starts while it
// is away, and names setting in each error. The schema of its tables is the one search_path of the URL, or
// else public. No attempt to connect lasts longer than dial, unless the URL sets a connect_timeout. Its
// TCP connection has to stand within dialLimit all the same.
func Open(ctx context.Context, setting, databaseURL string, dial time.Duration, opts ...store.Option) (*Database, error) {
	var schema string
	var fault error
	st, err := store.New(ctx, setting, databaseURL, append(opts, func(pool *pgxpool.Config) {
		if pool.ConnConfig.ConnectTimeout <= 0 {
			pool.ConnConfig.ConnectTimeout = dial
		}
		leaveDeadConnections(pool)
		schema, fault = pinSchema(setting, pool.ConnConfig.RuntimeParams)
	})...)
	if err != nil {
		return nil, err
	}
	if fault != nil {
		st.Close()
		return nil, fault
	}
	database := In(st, schema)
	database.apart = true
	return database, nil
}

// pinSchema answers the schema that the address gives as its search_path, in any letter case, or else public, and
// leaves that one value under that one name.
func pinSchema(setting string, params map[string]string) (string, error) {
	schema, named := defaultSchema, 0
	for given, value := range params {
		if strings.EqualFold(given, "search_path") {
			schema = value
			named++
		}
	}
	switch {
	case named > 1:
		return "", fmt.Errorf("%s: it names search_path more than once, in small letters and in capitals", setting)
	case schema == "" || strings.Trim(schema, "abcdefghijklmnopqrstuvwxyz0123456789_") != "":
		return "", fmt.Errorf("%s: its search_path is not the name of one schema, in which the tables of the NATS login stand, of the letters a to z, digits and _ alone", setting)
	}
	pgdsn.SetRuntimeParam(params, "search_path", schema)
	return schema, nil
}
