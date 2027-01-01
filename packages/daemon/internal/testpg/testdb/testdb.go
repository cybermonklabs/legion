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

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testpool"
)

const SkipMessage = "LEGION_TEST_PG_DSN is unset, so there is no Postgres to run the test against. Use an isolated database, never the sessions database that OMP_SESSION_SQL_DSN_FILE names.\n" +
	"In a Legion pod with legion-testpg on PATH, start the pod's own server and set the variable:\n" +
	"  export LEGION_TESTPG_DIR=${XDG_DATA_HOME:-$HOME/.local/share}/testpg LEGION_TEST_PG_DSN='postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable' && legion-testpg ensure\n" +
	"Elsewhere, start one and set the variable:\n" +
	"  docker run -d --name legion-pg --cpus 2 --memory 2g --shm-size 1g -e POSTGRES_USER=legion -e POSTGRES_PASSWORD=legion -e POSTGRES_DB=legion -p 127.0.0.1::5432 ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 -c pg_textsearch.compress_segments=off\n" +
	"  port=$(docker port legion-pg 5432/tcp | head -1 | sed 's/.*://')\n" +
	"  LEGION_TEST_PG_DSN=postgres://legion:legion@127.0.0.1:$port/legion go test ./..."

// RequireUnderBazel fails a test whose Bazel target has lost its Postgres server. rules_go's
// generated test main unsets GO_TEST_RUN_FROM_BAZEL, which the public test sets, before any test
// runs, so a test that must know Bazel runs it reads TEST_SRCDIR, as RequireUnderBazel does.
func RequireUnderBazel(t testing.TB) {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" && os.Getenv(dsnName) == "" {
		t.Fatalf("%s is unset in a Bazel test: its target gives it a Postgres server (services = [\"postgres\"] in the BUILD.bazel), so the target has lost that server, and a skip would report this test passed with nothing run", dsnName)
	}
}

func Database(t testing.TB, prefix string) string {
	t.Helper()
	plain := PlainDatabase(t, prefix)
	bounded, err := PoolBounded(os.Getenv(dsnName), plain)
	if err != nil {
		t.Fatal(err)
	}
	return bounded
}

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

func WithoutJIT(name string) string {
	return "alter database " + name + " set jit = off"
}

func GenericPlans(name string) string {
	return "alter database " + name + " set plan_cache_mode = force_generic_plan"
}

const insufficientPrivilege = "42501"

const objectInUse = "55006"

type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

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

func RandomName(prefix string) (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database name: %w", err)
	}
	return prefix + "_" + hex.EncodeToString(suffix[:]), nil
}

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

func DSNFile(t testing.TB, prefix string) (dsn, file string) {
	t.Helper()
	dsn = PlainDatabase(t, prefix)
	file = filepath.Join(t.TempDir(), "OMP_SESSION_SQL_DSN")
	if err := os.WriteFile(file, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dsn, file
}
