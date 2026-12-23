// Package testdb gives a test a Postgres database of its own on the devbox and CI Postgres that
// LEGION_TEST_PG_DSN names, dropped when the test ends, so no test sees another's rows; a proxy
// that holds or cuts a commit's reply (CommitFaults); and a pool whose transactions are cancelled
// between two statements (CancelAfterScan). Without that Postgres there is nothing to run against:
// a test is skipped, and on GitHub Actions, whose targets start the server, failed (ServerDSN).
// TableRows and ChangedTables (rows.go) read every table of a database's current schema whole, so
// a test can say which tables a write changed, a row changed in place among them, or that it
// changed none.
//
// Database is an empty database, as a URL a pgx pool opens (PoolBounded), and PlainDatabase the
// same as a URL any other client reads. Template copies one initial schema into isolated
// databases. internal/testpg's Clone and CloneStore use it with the daemon's migrations.
//
// This package imports no package of this module except internal/testwait, which imports none,
// and nothing added here may import another: migrating the template needs internal/store, so
// internal/testpg imports it, and a test binary of internal/store that imported internal/testpg
// back would be a cycle. Keeping the schema-free half apart is what lets internal/store's own
// tests take the same fixture every other package's tests take.
//
// DatabaseURL, CommitFaults, Outage and PoolBounded are the rewrites of LEGION_TEST_PG_DSN a test
// binary of this module makes, each through rewriteDSN; DatabaseURL's comment says which callers
// make them and what the check refuses.
package testdb

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/testpool"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// SkipMessage is what a test is skipped with when there is no Postgres to run it against, and
// failed with on GitHub Actions (ServerDSN). It is exported for the packages whose own check says
// the same thing (internal/daemon's state fixtures). It names the PostgreSQL 18 image with
// pgvector and pg_textsearch 1.5.1 preloaded (.github/ci-images.yaml's pgvector-textsearch row).
// The daemon's CI services use the same image, and its extensions are available to the migrations
// that run in a scratch Dispatch (docs/testing/the-server-legion_test_pg_dsn-names.md, "The server LEGION_TEST_PG_DSN names").
const SkipMessage = "LEGION_TEST_PG_DSN is unset, so there is no Postgres to run the test against. Use an isolated database, never the sessions database that OMP_SESSION_SQL_DSN_FILE names.\n" +
	"In a Legion pod with legion-testpg on PATH, start the pod's own server and set the variable:\n" +
	"  export LEGION_TESTPG_DIR=$XDG_DATA_HOME/testpg LEGION_TEST_PG_DSN='postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable' && legion-testpg ensure\n" +
	"Elsewhere, start one and set the variable:\n" +
	"  docker run -d --name legion-pg --cpus 2 --memory 2g --shm-size 1g -e POSTGRES_USER=legion -e POSTGRES_PASSWORD=legion -e POSTGRES_DB=legion -p 127.0.0.1::5432 ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6 -c pg_textsearch.compress_segments=off\n" +
	"  port=$(docker port legion-pg 5432/tcp | head -1 | sed 's/.*://')\n" +
	"  LEGION_TEST_PG_DSN=postgres://legion:legion@127.0.0.1:$port/legion go test ./..."

// RequireUnderBazel fails t where it runs as a Bazel test (TEST_SRCDIR, which Bazel sets for every
// test it runs) and LEGION_TEST_PG_DSN is unset; anywhere else it does nothing, and Template.Clone
// and PlainDatabase skip without the variable, or fail on GitHub Actions (ServerDSN). A test may
// call it first when its Bazel target gives it a Postgres server: one with services = ["postgres"]
// starts one, which sets the variable, so a run without it is a target that lost its server, and
// the skip would report the target passed with the test not run.
func RequireUnderBazel(t testing.TB) {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" && os.Getenv(dsnName) == "" {
		t.Fatalf("%s is unset in a Bazel test: its target gives it a Postgres server (services = [\"postgres\"] in the BUILD.bazel), so the target has lost that server, and a skip would report this test passed with nothing run", dsnName)
	}
}

// Database is the URL of a new, empty database named <prefix>_<random>, dropped at the test's end,
// for a pgx pool to open: store.Open, pgxpool, or a daemon's postgres_dsn. A pool opened on it
// holds the pool_max_conns LEGION_TEST_PG_DSN sets, or testpool.PoolConns where it sets no size
// (PoolBounded), so a test's pools do not grow with the machine's CPU count. A URL that libpq,
// pgx.Connect, psql, a scratch Dispatch or another child process reads is PlainDatabase's, which
// holds no pool key whatever LEGION_TEST_PG_DSN holds (poolKeys says why).
func Database(t testing.TB, prefix string) string {
	t.Helper()
	plain := PlainDatabase(t, prefix)
	bounded, err := PoolBounded(os.Getenv(dsnName), plain)
	if err != nil {
		t.Fatal(err)
	}
	return bounded
}

// PlainDatabase is Database's database as a URL that holds none of pgxpool's keys, even where
// LEGION_TEST_PG_DSN holds one (DatabaseURL takes them out): the URL a client other than a pgx
// pool reads (Database says which).
func PlainDatabase(t testing.TB, prefix string) string {
	t.Helper()
	dsn := ServerDSN(t)
	database, drop, err := create(dsn, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		if err := drop(ctx); err != nil {
			t.Error(err)
		}
	})
	return database
}

func create(dsn, prefix string) (string, func(context.Context) error, error) {
	admin, err := DatabaseURL(dsn, "postgres")
	if err != nil {
		return "", nil, err
	}
	name, err := RandomName(prefix)
	if err != nil {
		return "", nil, err
	}
	database, err := DatabaseURL(dsn, name)
	if err != nil {
		return "", nil, err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return "", nil, fmt.Errorf("connect to the admin database: %w", err)
	}
	if _, err := conn.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
		_ = conn.Close(ctx)
		return "", nil, fmt.Errorf("create %s: %w", name, err)
	}
	if _, err := conn.Exec(ctx, WithoutJIT(name)); err != nil {
		_ = Drop(ctx, conn, name)
		_ = conn.Close(ctx)
		return "", nil, fmt.Errorf("turn JIT off on %s: %w", name, err)
	}
	drop := func(ctx context.Context) error {
		defer func() { _ = conn.Close(context.Background()) }()
		if err := Drop(ctx, conn, name); err != nil {
			return fmt.Errorf("drop %s: %w", name, err)
		}
		return nil
	}
	return database, drop, nil
}

// WithoutJIT is the statement that turns JIT off for every session that connects to the database
// name from then on. The daemon's database is the one its operator names: a Kubernetes
// deployment's session store is Cloud SQL (docs/kubernetes/what-cloudsql-iam-puts-in-a-pod.md, session_store: cloudsql-iam), which
// lists LLVM JIT compilation among the features it does not support
// (https://cloud.google.com/sql/docs/postgres/features, "Unsupported features"), and a box's is
// whatever postgres_dsn names, whose jit a test cannot know. CI's Postgres image runs with jit =
// on, under which a statement whose estimate passes jit_above_cost compiles before it runs, so a
// test's time would hold compilation that a Cloud SQL store never pays. The setting is the
// database's, so it reaches every pool and process a test opens there, and it goes with the
// database: no setting of the server changes. A clone does not copy its template's settings, so
// every database here takes it when it is made (create and Template; docs/testing/a-database-a-go-test-creates.md,
// "A database a Go test creates").
func WithoutJIT(name string) string {
	return "alter database " + name + " set jit = off"
}

// GenericPlans is the statement that has every session that connects to the database name from
// then on plan each statement it prepares once, generically (plan_cache_mode =
// force_generic_plan), where PostgreSQL's default plans each of a session's first five runs of a
// prepared statement for its values. A daemon's pool keeps its connections for hours and so plans
// each statement a handful of times in all, but each clone a test takes is reached through new
// connections. The record's read of an issue (record's issueColumns) takes 2 to 6 ms to plan and
// under 2 ms to run, so with the default most of a test's database time would go to planning.
// Template.Clone runs it on each clone, beside WithoutJIT.
func GenericPlans(name string) string {
	return "alter database " + name + " set plan_cache_mode = force_generic_plan"
}

const insufficientPrivilege = "42501"

const objectInUse = "55006"

// Execer is the admin handle Drop needs: a forced drop and the read that identifies the database's
// backends when the test's teardown deadline ends.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Drop drops name, waiting out an autovacuum worker and a backend that has not exited yet.
// `drop database ... with (force)` terminates every other session of the database, which
// PostgreSQL refuses to a login that is neither superuser nor a member of pg_signal_backend as
// soon as one session belongs to another role — an autovacuum worker, which attaches to a
// database a test has just filled. Where the login may terminate every session, the drop then
// waits only a few seconds for those backends to exit, and answers 55006 while one has not.
//
// Both refusals are retried until ctx ends. A caller supplies the test binary's bound: a test's
// cleanup takes testwait.TeardownContext(t), which stays before go test's alarm and is finite
// under -timeout 0; Template.Main uses testwait.TeardownDeadline after m.Run has returned. That
// lets a correct teardown survive machine load but still ends a holder that never leaves, naming
// its backends. Any error that is not either refusal is the caller's at once.
//
// It lives here rather than in internal/testpg because this package imports no package of the
// module except internal/testwait, which imports none, so every package's tests can take it —
// internal/store's among them, whose own tests cannot import internal/testpg at all.
func Drop(ctx context.Context, admin Execer, name string) error {
	var (
		attempt  int
		last     error
		reason   string
		backends = "not read"
	)
	for {
		if cause := ctx.Err(); cause != nil {
			if last == nil {
				last = errors.New("no forced drop ran before its context ended")
				reason = "the context ended before a forced drop ran"
			}
			return dropDeadlineError(cause, last, attempt, reason, name, backends)
		}
		attempt++
		_, err := admin.Exec(ctx, "drop database "+name+" with (force)")
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) {
			if cause := ctx.Err(); cause != nil {
				if last == nil {
					last = err
					reason = "the forced drop did not finish before its context ended"
				}
				return dropDeadlineError(cause, last, attempt, reason, name, backends)
			}
			return err
		}
		switch pgErr.Code {
		case insufficientPrivilege:
			reason = "a session of another role, an autovacuum worker, holds the database and this login may not terminate it"
		case objectInUse:
			reason = "a backend the forced drop terminated has not exited"
		default:
			return err
		}
		last = err
		if read := holdingBackends(ctx, admin, name); read != "" {
			backends = read
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return dropDeadlineError(ctx.Err(), err, attempt, reason, name, backends)
		case <-timer.C:
		}
	}
}

func holdingBackends(ctx context.Context, admin Execer, name string) string {
	var backends string
	if err := admin.QueryRow(ctx, `select coalesce(string_agg(
		'pid=' || pid::text || ' type=' || coalesce(backend_type, 'not visible') ||
		' user=' || coalesce(usename, '') || ' state=' || coalesce(state, '') || ' wait=' ||
		coalesce(nullif(coalesce(wait_event_type, '') || '/' || coalesce(wait_event, ''), '/'), 'none'),
		'; ' order by pid), 'none')
		from pg_stat_activity where datname = $1 and pid <> pg_backend_pid()`, name).Scan(&backends); err != nil {
		return ""
	}
	return backends
}

func dropDeadlineError(cause, err error, attempts int, reason, name, backends string) error {
	return fmt.Errorf("%w (gave up dropping %s after %d attempt(s) before its context bound: %s; backends still holding %s: %s): %w",
		err, name, attempts, reason, name, backends, cause)
}

// RandomName is prefix with a random suffix, so two databases of one prefix never collide.
func RandomName(prefix string) (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database name: %w", err)
	}
	return prefix + "_" + hex.EncodeToString(suffix[:]), nil
}

// DatabaseURL is the URL of database on the server dsn names: dsn with its path replaced and every
// pool key taken out of its query (poolKeys), every other byte of the query kept. Its URL goes to
// readers that are no pool, and PoolBounded puts the pool keys back for a pool. Every database a
// test binary of this module names from LEGION_TEST_PG_DSN is named here — create above and
// Template — so one place reads each rewrite back, and no caller checks
// itself. The proxy URLs of CommitFaults and Outage and PoolBounded's pool URL are the other
// rewrites of a DSN this package makes, and they take the same check (rewriteDSN below). dsn is
// what LEGION_TEST_PG_DSN holds, which every caller read from that variable, and a refusal names
// it.
//
// A rewrite from which pgx reads anything other than dsn's reading with the change asked for is
// refused: another host, port, user or database, and another password, run-time parameter or
// connection setting (rewriteDSN's reading). Go's net/url ends the user name at the last `@` and
// it starts the query at the first `?`. libpq and pgx do neither. So a DSN whose host libpq reads
// as loopback, which is the only DSN the live proofs' shell guard admits
// (scripts/e2e/lib/loopback-dsn.sh), can rewrite into a URL pgx connects to another machine with.
//
// A refusal names which of host, port, user, database, credential (the password), parameters and
// connection settings pgx reads from the rewrite other than the connection the rewrite was asked
// for. It prints no value and no text of either parser, because the value it would print is the
// misreading itself: a password a parser reads as a host, a port or a database is printed as that
// host, port or database, and the text a parser quotes is the part of the string it stopped in. A
// string a parser refuses earns a fixed line naming which string it was, the caller's DSN or the
// rewrite built from it, and nothing more.
//
// What that costs a reader of a refusal: they learn which fields moved, and not what they moved
// to. The DSN is the caller's own, and the caller can read it.
//
// This check is the second of the two frames that hold a live proof to the server its caller
// named, and it is the one place the Go half of those frames is written. The first frame is that
// shell guard: it reads the caller's DSN with libpq before anything starts, and it reaches no
// further than the shell. The comment above require_loopback_dsn is the one place the shell half
// is written. testdb_test.go drives the cases of this check.
func DatabaseURL(dsn, database string) (string, error) {
	return rewriteDSN(dsnName, dsn, rewrite{database: database, pools: true})
}

const dsnName = "LEGION_TEST_PG_DSN"

const poolMaxConns = "pool_max_conns"

var poolKeys = map[string]bool{
	poolMaxConns: true, "pool_min_conns": true, "pool_min_idle_conns": true, "pool_max_conn_lifetime": true,
	"pool_max_conn_lifetime_jitter": true, "pool_max_conn_idle_time": true, "pool_health_check_period": true,
	"pool_ping_timeout": true,
}

func splitPoolPairs(rawQuery string) (pool, rest []string) {
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		key, _, _ := strings.Cut(pair, "=")
		if decoded, err := url.PathUnescape(key); err == nil && poolKeys[decoded] {
			pool = append(pool, pair)
		} else {
			rest = append(rest, pair)
		}
	}
	return pool, rest
}

// PoolBounded is dsn as a URL for a pgx pool, with the pool keys LEGION_TEST_PG_DSN sets (server,
// as the caller read it from that variable) in place of any dsn holds, and pool_max_conns set to
// testpool.PoolConns where server sets no size. dsn is a URL DatabaseURL made, which holds no pool
// key, or server itself. Every other byte of dsn's query is kept, since pgx reads it with its own
// libpq-style parser (pgconn's parse_url.go), which decodes only %XX and keeps a `+`, where Go's
// url.Values would write an encoded space back as `+` and drop a pair holding `;`. Only pgxpool
// reads a pool key (poolKeys), so its URL goes only to pools: Database's, Template's,
// internal/daemon's and internal/store's testDSN. DatabaseURL's and
// PlainDatabase's, which an admin connection, psql and a scratch Dispatch are given, hold none.
func PoolBounded(server, dsn string) (string, error) {
	parsed, err := url.Parse(server)
	if err != nil {
		return "", fmt.Errorf("%s: net/url refuses it", dsnName)
	}
	config, err := pgconn.ParseConfig(server)
	if err != nil {
		return "", fmt.Errorf("%s: pgx refuses it", dsnName)
	}
	pool, _ := splitPoolPairs(parsed.RawQuery)
	read := map[string]string{}
	for key, value := range config.RuntimeParams {
		if poolKeys[key] {
			read[key] = value
		}
	}
	if _, sized := read[poolMaxConns]; !sized {
		pool = append(pool, poolMaxConns+"="+strconv.Itoa(testpool.PoolConns))
		read[poolMaxConns] = strconv.Itoa(testpool.PoolConns)
	}
	return rewriteDSN(dsnName, dsn, rewrite{pools: true, pool: pool, poolRead: read})
}

type rewrite struct {
	database string
	host     string
	port     uint16
	pools    bool
	pool     []string
	poolRead map[string]string
	plain    bool
}

func (r rewrite) applied(read reading) reading {
	if r.database != "" {
		read.database = r.database
	}
	if r.host != "" {
		read.host, read.port = r.host, r.port
	}
	if r.pools {
		params := make(map[string]string, len(read.params)+len(r.poolRead))
		for key, value := range read.params {
			if !poolKeys[key] {
				params[key] = value
			}
		}
		maps.Copy(params, r.poolRead)
		read.params = params
	}
	if r.plain {
		read.settings.tls, read.settings.fallbacks = tlsReading{}, ""
	}
	return read
}

type reading struct {
	host     string
	port     uint16
	user     string
	database string
	password string
	params   map[string]string
	settings settings
}

type settings struct {
	connectTimeout           time.Duration
	tls                      tlsReading
	fallbacks                string
	kerberosSrvName          string
	kerberosSpn              string
	sslNegotiation           string
	sslCertMode              string
	minProtocol, maxProtocol string
	channelBinding           string
	requireAuth              string
}

type tlsReading struct {
	on, skipsName, verifiesChain, namesRoots, sendsCertificate bool
}

func tlsReadingOf(config *tls.Config) tlsReading {
	if config == nil {
		return tlsReading{}
	}
	return tlsReading{on: true, skipsName: config.InsecureSkipVerify, verifiesChain: config.VerifyPeerCertificate != nil,
		namesRoots: config.RootCAs != nil, sendsCertificate: len(config.Certificates) != 0 || config.GetClientCertificate != nil}
}

func (r reading) moved(asked reading) string {
	var fields []string
	for _, field := range []struct {
		name  string
		moved bool
	}{
		{"host", r.host != asked.host},
		{"port", r.port != asked.port},
		{"user", r.user != asked.user},
		{"database", r.database != asked.database},
		{"credential", r.password != asked.password},
		{"parameters", !maps.Equal(r.params, asked.params)},
		{"connection settings", r.settings != asked.settings},
	} {
		if field.moved {
			fields = append(fields, field.name)
		}
	}
	switch len(fields) {
	case 0:
		return ""
	case 1:
		return fields[0]
	default:
		return strings.Join(fields[:len(fields)-1], ", ") + " and " + fields[len(fields)-1]
	}
}

func readingOf(cfg *pgconn.Config) reading {
	fallbacks := make([]string, 0, len(cfg.Fallbacks))
	for _, fallback := range cfg.Fallbacks {
		fallbacks = append(fallbacks, fmt.Sprintf("%+v", tlsReadingOf(fallback.TLSConfig)))
	}
	return reading{host: cfg.Host, port: cfg.Port, user: cfg.User, database: cfg.Database, password: cfg.Password,
		params: maps.Clone(cfg.RuntimeParams), settings: settings{
			connectTimeout: cfg.ConnectTimeout, tls: tlsReadingOf(cfg.TLSConfig), fallbacks: strings.Join(fallbacks, ";"),
			kerberosSrvName: cfg.KerberosSrvName, kerberosSpn: cfg.KerberosSpn, sslNegotiation: cfg.SSLNegotiation,
			sslCertMode: cfg.SSLCertMode, minProtocol: cfg.MinProtocolVersion, maxProtocol: cfg.MaxProtocolVersion,
			channelBinding: cfg.ChannelBinding, requireAuth: cfg.RequireAuth,
		}}
}

func rewriteDSN(name, dsn string, want rewrite) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("%s: net/url refuses it", name)
	}
	before, err := pgconn.ParseConfig(dsn)
	if err != nil {
		return "", fmt.Errorf("%s: pgx refuses it", name)
	}
	read := readingOf(before)
	if want.database != "" {
		parsed.Path = "/" + want.database
	}
	if want.host != "" {
		parsed.Host = net.JoinHostPort(want.host, strconv.Itoa(int(want.port)))
	}
	if want.pools {
		_, rest := splitPoolPairs(parsed.RawQuery)
		parsed.RawQuery = strings.Join(append(rest, want.pool...), "&")
	}
	if want.plain {
		if parsed.RawQuery != "" {
			parsed.RawQuery += "&"
		}
		parsed.RawQuery += "sslmode=disable"
	}
	rewritten := parsed.String()
	after, err := pgconn.ParseConfig(rewritten)
	if err != nil {
		return "", fmt.Errorf("the rewrite of %s: pgx refuses it", name)
	}
	if moved := readingOf(after).moved(want.applied(read)); moved != "" {
		return "", fmt.Errorf(
			"the rewrite of %s is not the connection it was asked for: pgx reads another %s from it",
			name, moved)
	}
	return rewritten, nil
}

// DSNFile is a 0600 file under the test's temporary directory holding PlainDatabase's URL, as the
// providers Secret's key holds the session database's: the session database is read with
// pgx.Connect (internal/ompsessions), never through a pool.
func DSNFile(t testing.TB, prefix string) (dsn, file string) {
	t.Helper()
	dsn = PlainDatabase(t, prefix)
	file = filepath.Join(t.TempDir(), "OMP_SESSION_SQL_DSN")
	if err := os.WriteFile(file, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dsn, file
}
