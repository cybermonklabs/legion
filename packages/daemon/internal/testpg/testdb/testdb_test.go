package testdb

import (
	"context"
	"maps"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testpool"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The cases for DatabaseURL, the rewrite of LEGION_TEST_PG_DSN a test binary of this module
// makes. Its own comment says what the rewrite is checked against and why, and the comment above
// require_loopback_dsn in scripts/e2e/lib/loopback-dsn.sh says what the shell reads before a live
// proof starts. Those are the two places the frames of a live proof are written.
//
// The check rests on pgx reading these DSNs as libpq does. The pgconn/parse_url.go of the pgx
// this module's go.mod pins is written to match libpq's URI parser and says so in its first
// comment. That comment also lists the differences pgx makes on purpose, and the cases below meet
// one: pgx takes a query parameter libpq does not know, where libpq refuses the whole string.
// Where that pin is declared, and what a raise of it moves, are written in that same shell
// comment, which asks whoever raises pgx to drive the cases below again.
//
// The shapes the two parsers read differently are the point of the check, so each is driven here:
// the one measured in this pod, the ones the shell guard's own cases
// (scripts/e2e/lib/loopback-dsn.test.ts) found, and the six a password reaches a parser's own
// text in (the last six below). A refusal is one fixed line: it names the fields that moved, or
// which string a parser refused, and it holds no value. Each case asserts that whole line, and
// each case whose DSN carries a password asserts the line holds no part of that password.
func TestDatabaseURLRefusesARewriteThatMovesTheConnection(t *testing.T) {
	t.Setenv("PGPORT", "")
	t.Setenv("PGUSER", "legion_test")
	for _, tc := range []struct {
		name     string
		dsn      string
		database string
		want     string
		refuse   string
		secret   string
	}{
		{
			name:     "the DSN this pod's proofs run on",
			dsn:      "postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable",
			database: "legion_live_proof_1",
			want:     "postgres://legion_test@127.0.0.1:5433/legion_live_proof_1?sslmode=disable",
		},
		{
			name:     "a `?` right before the `@`, which the guard admits",
			dsn:      "postgres://evil.example?@localhost/db",
			database: "legion_live_proof_1",
			refuse:   "the rewrite of LEGION_TEST_PG_DSN: pgx refuses it",
		},
		{
			name:     "a `?` inside the user name",
			dsn:      "postgres://evil.example?x=@localhost/db",
			database: "legion_live_proof_1",
			refuse:   "the rewrite of LEGION_TEST_PG_DSN is not the connection it was asked for: pgx reads another host, user and parameters from it",
		},
		{
			name:     "a second `@` inside the authority",
			dsn:      "postgres://legion_test@localhost:5433@10.1.2.3/db",
			database: "legion_live_proof_1",
			refuse:   "LEGION_TEST_PG_DSN: pgx refuses it",
		},
		{
			name:     "a `dbname` the query sets",
			dsn:      "postgres://legion_test:s3cr3t@127.0.0.1:5433/postgres?dbname=other&sslmode=disable",
			database: "legion_live_proof_1",
			refuse:   "the rewrite of LEGION_TEST_PG_DSN is not the connection it was asked for: pgx reads another database from it",
			secret:   "s3cr3t",
		},
		{
			name:     "a password holding a `#`",
			dsn:      "postgres://legion:s3cr3t#x@localhost/db",
			database: "legion_live_proof_1",
			refuse:   "LEGION_TEST_PG_DSN: net/url refuses it",
			secret:   "s3cr3t",
		},
		{
			name:     "a Unix-socket host",
			dsn:      "postgres:///postgres?host=/var/run/postgresql&user=legion_test",
			database: "legion_live_proof_1",
			want:     "postgres:///legion_live_proof_1?host=/var/run/postgresql&user=legion_test",
		},
		{
			name:     "a password holding a percent-encoded byte",
			dsn:      "postgres://legion_test:p%FFss@127.0.0.1:5433/postgres?sslmode=disable",
			database: "legion_live_proof_1",
			want:     "postgres://legion_test:p%FFss@127.0.0.1:5433/legion_live_proof_1?sslmode=disable",
		},
		{
			name:     "the admin database the run's first rewrite asks for",
			dsn:      "postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable",
			database: "postgres",
			want:     "postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable",
		},
		{
			name:     "the issue's DSN at the run's first rewrite",
			dsn:      "postgres://evil.example?x=@localhost/db",
			database: "postgres",
			refuse:   "the rewrite of LEGION_TEST_PG_DSN is not the connection it was asked for: pgx reads another host, user and parameters from it",
		},
		{
			name:     "a password holding a `?`",
			dsn:      "postgres://u:12?SECRET@localhost/db",
			database: "legion_live_proof_1",
			refuse:   "the rewrite of LEGION_TEST_PG_DSN: pgx refuses it",
			secret:   "SECRET",
		},
		{
			name:     "a password holding a `/` and a `?`",
			dsn:      "postgres://legion:pa/ss?word@localhost/db",
			database: "legion_live_proof_1",
			refuse:   "LEGION_TEST_PG_DSN: net/url refuses it",
			secret:   "word",
		},
		{
			name:     "a password holding a `#` that leaves the DSN a URL",
			dsn:      "postgres://u:12#SECRET@localhost/db",
			database: "legion_live_proof_1",
			refuse:   "the rewrite of LEGION_TEST_PG_DSN is not the connection it was asked for: pgx reads another host, port, user, database and credential from it",
			secret:   "SECRET",
		},
		{
			name:     "a password holding a percent sign that starts no byte",
			dsn:      "postgres://legion:pa/s%zzword@localhost/db",
			database: "legion_live_proof_1",
			refuse:   "LEGION_TEST_PG_DSN: net/url refuses it",
			secret:   "s%zzword",
		},
		{
			name:     "a password holding a space, in a keyword/value string",
			dsn:      "host=localhost user=legion password=s3 cr3tword dbname=postgres",
			database: "legion_live_proof_1",
			refuse:   "LEGION_TEST_PG_DSN: pgx refuses it",
			secret:   "cr3tword",
		},
		{
			name:     "a password holding an `@`",
			dsn:      "postgres://legion:p@ss@localhost/db",
			database: "legion_live_proof_1",
			refuse:   "the rewrite of LEGION_TEST_PG_DSN is not the connection it was asked for: pgx reads another host and credential from it",
			secret:   "ss",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			own, err := DatabaseURL(tc.dsn, tc.database)
			if tc.want != "" {
				if err != nil {
					t.Fatalf("DatabaseURL refused %s: %v", tc.name, err)
				}
				if own != tc.want {
					t.Fatalf("the rewrite of %s is %s, want %s", tc.name, own, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("DatabaseURL took %s and answered %s, want a refusal", tc.name, own)
			}
			if err.Error() != tc.refuse {
				t.Fatalf("the refusal of %s is:\n%v\nwant:\n%s", tc.name, err, tc.refuse)
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("the refusal of %s prints the password:\n%v", tc.name, err)
			}
		})
	}
}

// PoolBounded gives a pool the URL pool keys LEGION_TEST_PG_DSN sets (server) in place of any the
// URL holds, and pool_max_conns=testpool.PoolConns where server sets no size: a size the DSN sets,
// as internal/daemon's daemonDSN sets one connection, is kept, whether the URL is server itself or
// a URL DatabaseURL made without it. It keeps every byte of the query it does not change: pgx
// reads the query with its own libpq-style parser, which decodes only %XX and keeps a `+`, so a
// query rebuilt by Go's encoder (`%20` written as `+`) would send the server another value.
func TestPoolBoundedHoldsThePoolUnlessTheDSNSizesItItself(t *testing.T) {
	t.Setenv("PGPORT", "")
	t.Setenv("PGUSER", "legion_test")
	for _, tc := range []struct {
		name, server, dsn, want string
		conns                   int32
	}{
		{"a DSN that sets no size", "postgres://legion_test@127.0.0.1:5433/run?sslmode=disable", "postgres://legion_test@127.0.0.1:5433/run?sslmode=disable",
			"postgres://legion_test@127.0.0.1:5433/run?sslmode=disable&pool_max_conns=4", testpool.PoolConns},
		{"a DSN with no query", "postgres://legion_test@127.0.0.1:5433/run", "postgres://legion_test@127.0.0.1:5433/run",
			"postgres://legion_test@127.0.0.1:5433/run?pool_max_conns=4", testpool.PoolConns},
		{"a DSN that sets its own size", "postgres://legion_test@127.0.0.1:5433/run?pool_max_conns=1&sslmode=disable", "postgres://legion_test@127.0.0.1:5433/run?pool_max_conns=1&sslmode=disable",
			"postgres://legion_test@127.0.0.1:5433/run?sslmode=disable&pool_max_conns=1", 1},
		{"a database URL made from a DSN that sets its own size", "postgres://legion_test@127.0.0.1:5433/legion?pool_max_conns=2&pool_min_conns=1&sslmode=disable", "postgres://legion_test@127.0.0.1:5433/run?sslmode=disable",
			"postgres://legion_test@127.0.0.1:5433/run?sslmode=disable&pool_max_conns=2&pool_min_conns=1", 2},
		{"a DSN whose options hold an encoded space", "postgres://legion_test@127.0.0.1:5433/run?options=-c%20search_path%3Dx&sslmode=disable", "postgres://legion_test@127.0.0.1:5433/run?options=-c%20search_path%3Dx&sslmode=disable",
			"postgres://legion_test@127.0.0.1:5433/run?options=-c%20search_path%3Dx&sslmode=disable&pool_max_conns=4", testpool.PoolConns},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PoolBounded(tc.server, tc.dsn)
			if err != nil {
				t.Fatalf("PoolBounded refused %s: %v", tc.dsn, err)
			}
			if got != tc.want {
				t.Fatalf("PoolBounded(%s, %s) = %s, want %s", tc.server, tc.dsn, got, tc.want)
			}
			config, err := pgxpool.ParseConfig(got)
			if err != nil {
				t.Fatalf("pgxpool refused %s: %v", got, err)
			}
			if config.MaxConns != tc.conns {
				t.Fatalf("a pool on %s holds %d connections, want %d", got, config.MaxConns, tc.conns)
			}
			before, err := pgxpool.ParseConfig(tc.dsn)
			if err != nil {
				t.Fatalf("pgxpool refused %s: %v", tc.dsn, err)
			}
			if !maps.Equal(config.ConnConfig.RuntimeParams, before.ConnConfig.RuntimeParams) {
				t.Fatalf("pgx reads the parameters %v from %s, want %v as from %s", config.ConnConfig.RuntimeParams, got, before.ConnConfig.RuntimeParams, tc.dsn)
			}
		})
	}
}

// DatabaseURL takes every key pgxpool reads out of the URL it makes, whatever LEGION_TEST_PG_DSN
// holds, and keeps every other byte of the query: its URL goes to readers that are no pool (an
// admin connection, psql, a scratch Dispatch), and pgx.Connect sends a pool key to the server as a
// setting the server refuses, where psql refuses the URL itself and Dispatch refuses one that sets
// pool_max_conns.
func TestDatabaseURLCarriesNoPoolKey(t *testing.T) {
	t.Setenv("PGPORT", "")
	t.Setenv("PGUSER", "legion_test")
	const dsn = "postgres://legion_test@127.0.0.1:5433/legion?pool_max_conns=2&options=-c%20search_path%3Dx&pool_min_conns=1&sslmode=disable"
	const want = "postgres://legion_test@127.0.0.1:5433/run?options=-c%20search_path%3Dx&sslmode=disable"
	got, err := DatabaseURL(dsn, "run")
	if err != nil {
		t.Fatalf("DatabaseURL refused %s: %v", dsn, err)
	}
	if got != want {
		t.Fatalf("DatabaseURL(%s) = %s, want %s", dsn, got, want)
	}
	config, err := pgconn.ParseConfig(got)
	if err != nil {
		t.Fatalf("pgx refused %s: %v", got, err)
	}
	for key := range config.RuntimeParams {
		if strings.HasPrefix(key, "pool_") {
			t.Errorf("pgx reads %s from %s, which pgx.Connect sends to the server", key, got)
		}
	}
}

// A rewrite with TLS off (Outage's) keeps every byte of the query it was given and appends
// sslmode=disable, which pgx reads over the sslmode the query held: an encoded space stays `%20`,
// where Go's url.Values would write it back as `+`, which pgx keeps as a literal plus with no
// error.
func TestAPlainRewriteKeepsTheQueryAndTurnsTLSOff(t *testing.T) {
	t.Setenv("PGPORT", "")
	t.Setenv("PGUSER", "legion_test")
	const dsn = "postgres://legion_test@127.0.0.1:5433/run?options=-c%20search_path%3Dx&sslmode=require"
	const want = "postgres://legion_test@127.0.0.1:6543/run?options=-c%20search_path%3Dx&sslmode=require&sslmode=disable"
	got, err := rewriteDSN("the test's DSN", dsn, rewrite{host: "127.0.0.1", port: 6543, plain: true})
	if err != nil {
		t.Fatalf("the plain rewrite of %s was refused: %v", dsn, err)
	}
	if got != want {
		t.Fatalf("the plain rewrite of %s = %s, want %s", dsn, got, want)
	}
	config, err := pgconn.ParseConfig(got)
	if err != nil {
		t.Fatalf("pgx refused %s: %v", got, err)
	}
	if config.TLSConfig != nil || len(config.Fallbacks) != 0 || config.RuntimeParams["options"] != "-c search_path=x" {
		t.Fatalf("pgx reads %s with TLS %t, %d fallbacks and options %q; want no TLS, no fallback and the options as given",
			got, config.TLSConfig != nil, len(config.Fallbacks), config.RuntimeParams["options"])
	}
}

// A LEGION_TEST_PG_DSN that sets one of pgxpool's keys, as a developer sizes a run's pools,
// reaches every reader on the server it names: a plain URL carries no pool key, so pgx.Connect
// connects with it, and a pool URL keeps the size the DSN set.
func TestADSNThatSetsAPoolSizeReachesEveryReader(t *testing.T) {
	dsn := ServerDSN(t)
	sized, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("LEGION_TEST_PG_DSN: net/url refuses it")
	}
	if sized.RawQuery != "" {
		sized.RawQuery += "&"
	}
	sized.RawQuery += "pool_max_conns=2"
	t.Setenv("LEGION_TEST_PG_DSN", sized.String())

	plain := PlainDatabase(t, "legion_testdb_pool_key")
	conn, err := pgx.Connect(t.Context(), plain)
	if err != nil {
		t.Fatalf("connect to the plain database: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var one int
	if err := conn.QueryRow(t.Context(), "select 1").Scan(&one); err != nil {
		t.Fatalf("read on the plain database: %v", err)
	}

	config, err := pgxpool.ParseConfig(Database(t, "legion_testdb_pool_key"))
	if err != nil {
		t.Fatalf("pgxpool refuses the pool URL: %v", err)
	}
	if config.MaxConns != 2 {
		t.Fatalf("a pool on the pool URL holds %d connections, want the 2 LEGION_TEST_PG_DSN sets", config.MaxConns)
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open a pool on the pool URL: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatalf("ping the pool: %v", err)
	}
}

// rewriteDSN refuses a rewrite from which pgx reads any value other than the one asked for, not
// only another host, port, user or database: a run-time parameter, such as options, and a password
// (named the credential) are read from the URL too, and each is named in the refusal with no value.
func TestARewriteThatChangesAnyValuePgxReadsIsRefused(t *testing.T) {
	t.Setenv("PGPORT", "")
	t.Setenv("PGUSER", "legion_test")
	withPassword := func(password string) string {
		return (&url.URL{Scheme: "postgres", User: url.UserPassword("legion_test", password), Host: "127.0.0.1:5433", Path: "/run"}).String()
	}
	for _, tc := range []struct{ name, from, to, moved string }{
		{"an option", "postgres://legion_test@127.0.0.1:5433/run?options=-c%20search_path%3Dx", "postgres://legion_test@127.0.0.1:5433/run?options=-c+search_path%3Dx", "parameters"},
		{"a password", withPassword("first"), withPassword("second"), "credential"},
		{"a connection setting", "postgres://legion_test@127.0.0.1:5433/run?sslmode=disable", "postgres://legion_test@127.0.0.1:5433/run?sslmode=require", "connection settings"},
		{"nothing", "postgres://legion_test@127.0.0.1:5433/run?sslmode=disable", "postgres://legion_test@127.0.0.1:5433/run?sslmode=disable", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, err := pgconn.ParseConfig(tc.from)
			if err != nil {
				t.Fatal(err)
			}
			to, err := pgconn.ParseConfig(tc.to)
			if err != nil {
				t.Fatal(err)
			}
			if got := readingOf(to).moved(readingOf(from)); got != tc.moved {
				t.Fatalf("the fields that moved from %s to %s = %q, want %q", tc.from, tc.to, got, tc.moved)
			}
		})
	}
}

// RequireUnderBazel fails a Bazel test (TEST_SRCDIR set) that has no LEGION_TEST_PG_DSN, and lets
// every other test go on: a Bazel test with a server, and a go test with or without one, which
// Template and PlainDatabase then skip, or fail on GitHub Actions (ServerDSN).
func TestRequireUnderBazelFailsABazelTestWithNoServerAlone(t *testing.T) {
	const server = "postgres://legion_test@127.0.0.1:5433/legion_test"
	for _, tc := range []struct {
		name, srcdir, dsn string
		fails             bool
	}{
		{name: "a Bazel test with no server", srcdir: "/runfiles", fails: true},
		{name: "a Bazel test with a server", srcdir: "/runfiles", dsn: server},
		{name: "a go test with no server"},
		{name: "a go test with a server", dsn: server},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEST_SRCDIR", tc.srcdir)
			t.Setenv("LEGION_TEST_PG_DSN", tc.dsn)
			recorder := &fatalRecorder{TB: t}
			returned := false
			testwait.Returns(t, "RequireUnderBazel to return or fail", func() {
				RequireUnderBazel(recorder)
				returned = true
			})
			if tc.fails {
				if returned || !strings.HasPrefix(recorder.message, "LEGION_TEST_PG_DSN is unset in a Bazel test") {
					t.Fatalf("RequireUnderBazel returned %t and failed the test with %q, want it to fail the test saying LEGION_TEST_PG_DSN is unset in a Bazel test", returned, recorder.message)
				}
				return
			}
			if !returned || recorder.message != "" {
				t.Fatalf("RequireUnderBazel returned %t and failed the test with %q, want it to return and fail nothing", returned, recorder.message)
			}
		})
	}
}
