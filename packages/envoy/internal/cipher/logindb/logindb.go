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
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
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

// copiesMigration makes the table that AnotherServes reads.
const copiesMigration = "0004_login_copies.up.sql"

// MigrationDue says whether Migrate has something to do or to refuse. It waits for no lock of a broker
// that is migrating. Where askable is false, no answer of AnotherServes counts until Migrate has ended: it
// refuses this database, or it makes the table of the copies, in which a copy of an older release never writes.
func (d *Database) MigrationDue(ctx context.Context) (due, askable bool, err error) {
	migrations, err := pgmigrate.LoadBuilt(d.migrations.Files, "migrations")
	if err != nil {
		return false, false, fmt.Errorf("the migrations of the NATS login: %w", err)
	}
	recorded, err := pgmigrate.ReadRecorded(ctx, d.Pool, versionTable)
	if err != nil {
		return false, false, fmt.Errorf("read which tables of the NATS login are made: %w", err)
	}
	check := pgmigrate.CheckRecorded(migrations, recorded)
	due = len(check.Pending)+len(check.Backfills)+len(check.Refusals) > 0
	return due, len(check.Refusals) == 0 && !slices.Contains(check.Pending, copiesMigration), nil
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

// CheckVersions reads what the login's database records against this release's list, and writes nothing.
func (d *Database) CheckVersions(ctx context.Context) (*pgmigrate.VersionCheck, error) {
	return d.store.CheckSetVersions(ctx, d.migrations)
}

const servesWithin = 10 * time.Second

// Serve records that process, one copy of the auth service, lets sign-ins in at this moment. A copy that
// does so calls it every few seconds.
func (d *Database) Serve(ctx context.Context, process string) error {
	table := pgx.Identifier{d.Schema, "login_copies"}.Sanitize()
	if _, err := d.Pool.Exec(ctx, `with gone as (delete from `+table+` where copy <> $1 and served_at < clock_timestamp() - interval '1 day')
		insert into `+table+` as c (copy, served_at) values ($1, clock_timestamp())
		on conflict (copy) do update set served_at = excluded.served_at`, process); err != nil {
		return fmt.Errorf("record that this copy lets sign-ins in: %w", err)
	}
	return nil
}

// AnotherServes says whether another copy than process has let sign-ins in within the last 10 seconds. It
// fails where the table of the copies is not made yet: then nobody can say.
func (d *Database) AnotherServes(ctx context.Context, process string) (bool, error) {
	var serves bool
	if err := d.Pool.QueryRow(ctx, `select exists (select from `+pgx.Identifier{d.Schema, "login_copies"}.Sanitize()+`
		where copy <> $1 and served_at > clock_timestamp() - $2::interval)`, process, servesWithin).Scan(&serves); err != nil {
		return false, fmt.Errorf("ask whether another copy lets sign-ins in: %w", err)
	}
	return serves, nil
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
	readyingLimit  = 5 * time.Second
	preparingLimit = 5 * time.Second
)

// OpenPool opens a pool of size connections of its own to d for use, and does not wait for them. The pool
// opens them all at once and keeps them, since a login that waits for a new one can run out of its time
// where the database stands far away. Their ages are spread, so that they do not all end together.
//
// A login that takes a connection nobody used for a second does not wait for a ping of it, as it would in
// pgxpool: that is one more trip. The pool looks for the end of the connection without a question to the
// server, and leaves only one that has ended.
//
// The pool calls ready on each new connection, for the statements that a login makes on it. One that the
// database refuses something there stays in the pool, since the tables may be missing still, and
// PreparePools calls ready on it again. One that gives no answer leaves the pool.
func (d *Database) OpenPool(use string, size int, ready func(context.Context, *pgx.Conn) error) (*pgxpool.Pool, error) {
	config := d.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = int32(size), int32(size), 0
	config.MaxConnLifetimeJitter = max(config.MaxConnLifetimeJitter, config.MaxConnLifetime)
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
// and before the first login: it holds all connections of a pool at once, so that it also waits for one
// that is just opening. It ends within preparingLimit. A connection that it could not get or prepare by
// then keeps the statements that it has, which it logs: the first login on it takes the trips more, and can
// run out of its time.
func (d *Database) PreparePools(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, preparingLimit)
	defer cancel()
	d.mu.Lock()
	pools := slices.Clone(d.pools)
	d.mu.Unlock()
	var preparing sync.WaitGroup
	for _, pool := range pools {
		taken := make([]*pgxpool.Conn, pool.Config().MaxConns)
		left := make([]error, len(taken))
		for i := range taken {
			preparing.Go(func() {
				if taken[i], left[i] = pool.Acquire(ctx); left[i] == nil {
					left[i] = pool.ready(ctx, taken[i].Conn())
				}
			})
		}
		defer func() {
			for _, conn := range taken {
				if conn != nil {
					conn.Release()
				}
			}
			if left = slices.DeleteFunc(left, func(err error) bool { return err == nil }); len(left) > 0 {
				slog.Warn("the NATS login's database: connections without the statements of a login", "pool", pool.use, "connections", len(left), "error", left[0])
			}
		}()
	}
	preparing.Wait()
}

const (
	dialLimit         = 2 * time.Second
	unansweredLimit   = 25 * time.Second
	idleInTransaction = time.Minute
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
	config.BeforeClose = closeUnanswered
	dialer := &net.Dialer{
		Timeout:         dialLimit,
		Control:         endUnacknowledged,
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 10 * time.Second, Interval: 5 * time.Second, Count: 3},
	}
	config.ConnConfig.DialFunc = dialer.DialContext
}

// closeUnanswered closes the socket of a connection that pgx has given up, after a read without an
// answer. Without it pgx waits 15 seconds for the server's end of that connection, and the pool opens no
// other in its place until then. pgx still asks the server to cancel the statement, on a connection of
// its own, and the pool waits for that. The cost: a server that was only slow logs a reset connection.
func closeUnanswered(conn *pgx.Conn) {
	if conn.IsClosed() {
		_ = conn.PgConn().Conn().Close()
	}
}

// Apart says whether the tables stand in a database of their own, which Open opened.
func (d *Database) Apart() bool { return d.apart }

// Close closes the database where it stands apart. Whoever opened the one of In closes that.
func (d *Database) Close() {
	if d.apart {
		d.store.Close()
	}
}

const (
	defaultSchema            = "public"
	idleInTransactionSetting = "idle_in_transaction_session_timeout"
)

// Open answers the database at databaseURL without a connection to it, so that the broker starts while it
// is away, and names setting in each error. The schema of its tables is the one search_path of the URL, or
// else public. No attempt to connect lasts longer than dial, unless the URL sets a connect_timeout. Its
// TCP connection has to stand within dialLimit all the same. The server ends a connection that says
// nothing for a minute within a transaction, unless the URL sets idle_in_transaction_session_timeout: a
// dead one would keep its locks.
func Open(ctx context.Context, setting, databaseURL string, dial time.Duration, opts ...store.Option) (*Database, error) {
	var schema string
	var fault error
	st, err := store.New(ctx, setting, databaseURL, append(opts, func(pool *pgxpool.Config) {
		if pool.ConnConfig.ConnectTimeout <= 0 {
			pool.ConnConfig.ConnectTimeout = dial
		}
		leaveDeadConnections(pool)
		params := pool.ConnConfig.RuntimeParams
		if _, fault = pinParam(setting, params, idleInTransactionSetting, strconv.FormatInt(idleInTransaction.Milliseconds(), 10)); fault == nil {
			schema, fault = pinSchema(setting, params)
		}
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

func pinSchema(setting string, params map[string]string) (string, error) {
	schema, err := pinParam(setting, params, "search_path", defaultSchema)
	if err != nil {
		return "", err
	}
	if schema == "" || strings.Trim(schema, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
		return "", fmt.Errorf("%s: its search_path is not the name of one schema, in which the tables of the NATS login stand, of the letters a to z, digits and _ alone", setting)
	}
	return schema, nil
}

// pinParam answers the value that the address gives name, in any letter case, or else otherwise, and
// leaves that one value under that one name.
func pinParam(setting string, params map[string]string, name, otherwise string) (string, error) {
	value, named := otherwise, 0
	for given, itsValue := range params {
		if strings.EqualFold(given, name) {
			value = itsValue
			named++
		}
	}
	if named > 1 {
		return "", fmt.Errorf("%s: it names %s more than once, in small letters and in capitals", setting, name)
	}
	pgdsn.SetRuntimeParam(params, name, value)
	return value, nil
}
