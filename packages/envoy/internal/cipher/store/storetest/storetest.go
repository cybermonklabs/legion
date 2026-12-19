// Package storetest gives each Postgres-backed broker test a migrated database of its own on the
// BROKER_TEST_DATABASE_URL server, dropped when the test ends. Every broker package's tests run
// against one server at once, and the poller's passes act on every row of their tables, so tests
// that shared tables would act on each other's rows; with a database per test no test can see
// another's rows, in its own package, a sibling package, or a concurrent run of either.
//
// Each test's database is a file copy of a template migrated once per login and migration set on
// the server (template), so a test pays one create database, not the broker's whole migration set.
// A database of its own also gives each test its own copy of the broker's database-wide advisory
// locks: advisory.Migrate and the serving beat's advisory.Serving class. In
// one shared database, every test's migration and every serving beat waited for those
// of every other test of every package of the run, and the tests of a package could not run at
// once.
//
// The daemon's testpg makes a template of the test binary's own and drops it, and its clones, in
// the package's TestMain. Dispatch's storetest does the same for a template its package makes of
// its own (OpenFrom's, a Filled's), but Open's template is its login's on the server, one per
// login and migration set, as this harness's is. This harness differs from Dispatch's in two
// ways:
//   - Nothing drops the template, where a process that builds Dispatch's Open template drops each
//     other dispatch_shared_v1_ template of its login that no running test process holds, and
//     never a broker_template_ one: every broker test binary of a run, and of every later run of
//     the same migration set on that server, that connects as one login copies that login's one
//     template, so no binary owns it, and none could drop it while another copies it. There is one
//     template per administrator login and authority contract, owned by that login, because
//     Postgres copies a database only for its owner or a superuser unless it is marked as a
//     template. Each clone keeps administrator ownership of the database and schema, fixed
//     cipher_migrate ownership of application objects, and a separate serving LOGIN.
//     CI gives each job a server of its own. A server that outlives runs (a dev box's) keeps one
//     template per login and migration set, which drop database reclaims when no run is using it.
//     The name includes the embedded migration set, rights registry and fixture bootstrap
//     contract. A change to MigrateAll alone still requires removing an old template when a
//     test must exercise that runner again.
//   - A test drops its own database in its own cleanup and waits for the drop's checkpoint, where
//     Dispatch's drops run in the background and its TestMain waits for them: no package of the
//     broker needs a TestMain for its databases, so nothing would wait for a drop left running.
//
// This harness owns one admin pool per test binary for BROKER_TEST_DATABASE_URL: that login and
// database outlive the binary. Calls to testdb.DatabaseOn use direct connections so they cannot
// keep a temporary login or admin database open.
//
// A test binary that -timeout ends leaves the databases of the tests it was running behind
// (broker_test_<hex>), as every harness here does on a kill; on a long-lived server they are
// dropped by hand when no run is going (docs/testing.md, "A database a Go test creates").
//
// It also writes the rows only a database writer other than the broker could (Exec,
// ForgeRequestSignature, CopyAsOtherKind), for the tests that pin what a release or an
// authentication refuses. It is an ordinary package rather than a _test.go file so every broker
// package can import it.
package storetest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
	"github.com/sjawhar/envoy/testservicetiming"
)

// DatabaseURLEnv names the Postgres server the broker's tests run against.
const DatabaseURLEnv = "BROKER_TEST_DATABASE_URL"

// serverURL gives each connection the test binary's deadline rather than pgx's
// default connect bound. PostgreSQL is required for database-backed broker tests.
func serverURL(t testing.TB) string {
	t.Helper()
	return testdb.WithConnectDeadline(t, rawServerURL(t))
}

func rawServerURL(t testing.TB) string {
	t.Helper()
	raw := os.Getenv(DatabaseURLEnv)
	if raw == "" {
		t.Fatal(DatabaseURLEnv + " must be set to run Postgres-backed broker tests")
	}
	return raw
}

var openAdminPool = sync.OnceValues(func() (*testdb.AdminPool, error) {
	return testdb.OpenAdminPool(os.Getenv(DatabaseURLEnv))
})

func adminPool(t testing.TB) *testdb.AdminPool {
	t.Helper()
	rawServerURL(t)
	pool, err := openAdminPool()
	if err != nil {
		t.Fatalf("open the broker test admin pool: %v", err)
	}
	return pool
}

// testSchema is the schema the template's tables are migrated into, and every clone's connection
// string names as its search_path.
const testSchema = "broker_test"

// templates holds, by the server's URL less its connect bound (testdb.ServerKey), which each
// test's URL carries a value of its own for, the one call (sync.OnceValues) that finds or makes
// the template of that URL's login and migration set, so a test process asks the server once. A
// URL of another login is another key, so each login's call finds that login's own template.
var templates sync.Map

// templateLockKey serializes fixed-role validation and template creation across
// every broker test binary, login and source database on the server.
const templateLockKey = "envoy broker storetest template"

// lockDatabase is the database of the server templateLockKey is taken in: one every Postgres
// server has, which the template is never copied from (a database a session is connected to
// cannot be a template's source, so template1 would be the wrong one).
const lockDatabase = "postgres"

// template finds or builds the administrator login's template. Every process
// validates the shared fixed roles under the server-wide lock before using an
// existing template. The cache key includes migrations, rights and fixture setup.
func template(t testing.TB, raw string) string {
	t.Helper()
	entry, _ := templates.LoadOrStore(testdb.ServerKey(raw), sync.OnceValues(func() (string, error) {
		// The template's timing line, once per server URL of the binary (testservicetiming.Template):
		// the seconds this process took to find or build it.
		began := time.Now()
		name, err := makeTemplate(raw)
		if err != nil {
			return "", err
		}
		return name, testservicetiming.Template(time.Since(began), testdb.Endpoint(raw))
	}))
	name, err := entry.(func() (string, error))()
	if err != nil {
		t.Fatalf("broker test template database: %v", err)
	}
	return name
}

// loginKey is the first 12 hex digits of the SHA-256 of login, the part of the template's name,
// and of its builds' names, that is the login's own. The login's name itself would not do: it may
// hold any character and run to 63 bytes, the most a Postgres identifier holds, where its hash
// keeps both names identifier-safe and bounded: broker_template_<16 hex>_<12 hex> is 45 bytes,
// and a build's broker_template_build_<12 hex>_<16 hex> (testdb.NewDatabaseName) is 51.
func loginKey(login string) string {
	sum := sha256.Sum256([]byte(login))
	return hex.EncodeToString(sum[:6])
}

// templateDigest includes administrator bootstrap changes which are not embedded
// migrations. A template made with a different authority contract is never reused.
func templateDigest() (string, error) {
	policy, err := store.DatabaseRightsJSON()
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	sum.Write([]byte("restricted-logins-v1\n"))
	sum.Write(policy)
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// makeTemplate finds or makes the template of raw's login and migration set, as template says, and
// answers its name. It has no t: template calls it once per server URL (templates) for every test
// that asks, so it answers what failed as an error, which template fails its test with, the
// give-up of its wait for templateLockKey (takeTemplateLock) among them.
func makeTemplate(raw string) (_ string, resultErr error) {
	digest, err := templateDigest()
	if err != nil {
		return "", err
	}
	server, err := url.Parse(raw)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		return "", fmt.Errorf("%s does not parse", DatabaseURLEnv)
	}
	ctx := context.Background()
	// The once result is shared by all callers, so its statement deadline belongs to the test
	// process, not the subtest that first asks for the template.
	if end, bounded := testwait.MainGiveUpAt(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end)
		defer cancel()
	}
	conn, err := connectFixtureAdmin(ctx, testdb.DatabaseURL(*server, lockDatabase))
	if err != nil {
		return "", fmt.Errorf("connect to the %s database of the template's server: %w", lockDatabase, err)
	}
	defer conn.Close(ctx)
	// The login is the one every database made below is owned by, and every copy is made as.
	var login string
	if err := conn.QueryRow(ctx, "select current_user").Scan(&login); err != nil {
		return "", fmt.Errorf("read the login of the template's server: %w", err)
	}
	key := loginKey(login)
	name := "broker_template_" + digest[:16] + "_" + key
	builds := "broker_template_build_" + key
	// An interrupted drop database leaves its row with datconnlimit = -2 (Postgres 16, and 15.4,
	// 14.9, 13.12, 12.16 and 11.21). find treats that invalid database as missing and returns "".
	find := func() (string, error) {
		var exists bool
		if err := conn.QueryRow(ctx, "select exists (select from pg_database where datname = $1 and datconnlimit <> -2)", name).Scan(&exists); err != nil {
			return "", fmt.Errorf("look for the template: %w", err)
		}
		if !exists {
			return "", nil
		}
		return name, nil
	}
	release, err := takeTemplateLock(conn)
	if err != nil {
		return "", err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := release(cleanup); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("release the template lock: %w", err))
		}
	}()
	if err := prepareFixedRoles(ctx, conn); err != nil {
		return "", err
	}
	// The deferred unlock runs before conn closes. Even an existing template
	// cannot skip the fixed-role validation above.
	if found, err := find(); err != nil || found != "" {
		return found, err
	}
	drop := func(database string) error {
		_, err := conn.Exec(ctx, "drop database if exists "+pgx.Identifier{database}.Sanitize()+" with (force)")
		return err
	}
	// No valid template exists under the template lock, so any database of this name was left
	// invalid by an interrupted drop. Postgres refuses to copy it or connect to it, and its name
	// would block the final rename.
	if err := drop(name); err != nil {
		return "", fmt.Errorf("drop the invalid template %s: %w", name, err)
	}
	// A build can remain on the server if its process died before renaming it, a build step failed
	// while its process lived on, or the connection holding the lock was lost. Sweep only databases
	// this login owns that bear its builds' name. Only the owner or a superuser can drop a database,
	// and another login's leftover is that login's to drop when it next builds.
	rows, err := conn.Query(ctx, `select datname from pg_database
		where datdba = (select oid from pg_roles where rolname = current_user) and starts_with(datname, $1)`, builds+"_")
	if err != nil {
		return "", fmt.Errorf("list unfinished template builds: %w", err)
	}
	leftovers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("list unfinished template builds: %w", err)
	}
	// testdb.Drop tries again while a session keeps the build, until its context ends. makeTemplate
	// has no t, so the sweep's drops end where takeTemplateLock's wait gives up, at the test
	// binary's deadline less the margin (testwait.MainGiveUpAt), and a build a client never stops
	// reconnecting to fails the test that asked for the template, naming its backends, before go
	// test's alarm. Under -timeout 0 they have no end, as that wait has none.
	for _, leftover := range leftovers {
		if err := testdb.Drop(ctx, conn, leftover); err != nil {
			return "", fmt.Errorf("drop the unfinished template build %s: %w", leftover, err)
		}
	}
	build, err := testdb.NewDatabaseName(builds)
	if err != nil {
		return "", err
	}
	if _, err := conn.Exec(ctx, "create database "+build+" strategy file_copy"); err != nil {
		return "", fmt.Errorf("create the template build: %w", err)
	}
	// The migrations run as production's do, with JIT off. Each copy of the template takes the
	// setting itself (testdb.DatabaseOn), since a copy does not keep its template's settings.
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(build)); err != nil {
		return "", fmt.Errorf("turn JIT off in the template build: %w", err)
	}
	if err := migrateTemplate(ctx, server, build); err != nil {
		return "", err
	}
	// The terminate ends only client sessions, since the login that builds can be one that is not a
	// superuser, and Postgres refuses such a login the end of an autovacuum worker, which has no role,
	// unless it holds pg_signal_autovacuum_worker ("permission denied to terminate process"): a worker
	// can visit the build its migrations have just filled. The rename below ends those workers itself:
	// it sends each autovacuum worker in the database SIGTERM and waits up to 5 s for it to end
	// (RenameDatabase, through CountOtherDBBackends).
	for _, statement := range []string{
		"select pg_terminate_backend(pid) from pg_stat_activity where datname = '" + build + "' and pid <> pg_backend_pid() and backend_type = 'client backend'",
		"alter database " + build + " with allow_connections false",
		"alter database " + build + " rename to " + name,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return "", fmt.Errorf("finish the template (%s): %w; %s", statement, err, finishFailure(ctx, conn, build, err))
		}
	}
	return name, nil
}

// finishFailure is what makeTemplate adds to the error of a statement that finishes the build and
// fails, so that a refusal says whose session it was: Postgres's detail of failure, and each
// backend still in build other than conn's own, by its type and login, read on conn after the
// failure. A worker that the rename waited 5 s for and could not end is one such backend.
// pg_stat_activity shows a backend's type only to a login that has the privileges of its role or of
// pg_read_all_stats, and an autovacuum worker has no role, so to a login without the privileges of
// pg_read_all_stats such a worker's type is not visible.
func finishFailure(ctx context.Context, conn *pgx.Conn, build string, failure error) string {
	detail := "no detail"
	var postgres *pgconn.PgError
	if errors.As(failure, &postgres) && postgres.Detail != "" {
		detail = "detail: " + postgres.Detail
	}
	rows, err := conn.Query(ctx, `select format('%s (login %s)', coalesce(backend_type, 'type not visible'), coalesce(usename, '<none>'))
		from pg_stat_activity where datname = $1 and pid <> pg_backend_pid() order by pid`, build)
	if err != nil {
		return detail + "; the backends still in the build could not be read: " + err.Error()
	}
	backends, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return detail + "; the backends still in the build could not be read: " + err.Error()
	}
	if len(backends) == 0 {
		return detail + "; backends still in the build: none"
	}
	return detail + "; backends still in the build: " + strings.Join(backends, ", ")
}

// templateLockWait is what takeTemplateLock's wait waits for, as its give-up names it.
var templateLockWait = fmt.Sprintf("the template lock (session advisory lock hashtext('%s') on the server's %s database)", templateLockKey, lockDatabase)

// takeTemplateLock takes templateLockKey on conn, makeTemplate's connection to the server's
// lockDatabase. makeTemplate releases it before closing conn. It has no t, so the
// lock wait uses the shared form for a helper with none (testwait.ReceiveInHelper),
// whose one bound is the test binary's deadline less the margin: the lock statement runs on a
// goroutine of its own, and when the wait gives up the statement is cancelled, and its goroutine
// has returned, before the wait's give-up is returned. That text names the lock, so the failure of
// a test behind a process that holds the lock and never gives it back names the lock too, where a
// wait with no end would run into go test's alarm. A statement that took the lock as the wait
// gave up leaves it held until makeTemplate closes conn. The server ends a cancelled statement's
// wait on the cancel request pgx sends from a goroutine of its own once the statement has
// returned, so a process that exits at once can leave its backend waiting on the server until the
// holder lets the lock go.
func takeTemplateLock(conn *pgx.Conn) (func(context.Context) error, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		release func(context.Context) error
		err     error
	}
	taken := make(chan result, 1)
	go func() {
		release, err := advisory.Hold(ctx, conn, advisory.StoretestTemplate())
		taken <- result{release, err}
	}()
	got, gaveUp := testwait.ReceiveInHelper("storetest", templateLockWait, taken)
	if gaveUp != nil {
		// Cancellation closes this owned connection. No ambiguous acquisition
		// can return a possibly locked backend to a pool.
		cancel()
		<-taken
		return nil, gaveUp
	}
	if got.err != nil {
		return nil, fmt.Errorf("take the template lock: %w", got.err)
	}
	return got.release, nil
}

// migrateTemplate prepares the administrator boundary, then uses the production
// prepared opener and its one migration runner. Only cipher_migrate owns objects.
func migrateTemplate(ctx context.Context, server *url.URL, build string) (resultErr error) {
	adminURL := testdb.DatabaseURL(*server, build, "search_path="+testSchema)
	conn, err := connectFixtureAdmin(ctx, adminURL)
	if err != nil {
		return fmt.Errorf("connect to the template build: %w", err)
	}
	defer conn.Close(ctx)
	login, password, err := createFixtureLogin(ctx, conn, "broker_template_migrate", true)
	if err != nil {
		return err
	}
	defer func() {
		resultErr = errors.Join(resultErr, dropFixtureLogin(ctx, conn, build, login))
	}()
	if err := prepareDatabase(ctx, conn, build, login, true); err != nil {
		return err
	}
	st, err := store.OpenPreparedMigrations(ctx, loginURL(adminURL, login, password))
	if err != nil {
		return fmt.Errorf("open the prepared template migration: %w", err)
	}
	defer st.Close()
	if err := st.MigrateAll(ctx); err != nil {
		return fmt.Errorf("migrate the template build: %w", err)
	}
	return nil
}

// URL returns a restricted serving LOGIN on a migrated clone of its own. Params
// retain raw query pairs, including the broker_test search_path and pool settings.
// AdminURL, AdminPool and MigrationURL request another capability on that clone.
func URL(t testing.TB, params ...string) string {
	t.Helper()
	raw := serverURL(t)
	name := template(t, raw)
	return newFixture(t, name, params...).ServingURL
}

// Open is store.Open on a fresh URL(t, params...), closed when t ends.
func Open(t testing.TB, params ...string) *store.Store {
	t.Helper()
	st, err := store.Open(testwait.Context(t), URL(t, params...))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// RepeatableReadByDefault opens a second pool on st's database whose connections begin every
// transaction at REPEATABLE READ unless it names a level (default_transaction_isolation), closed
// when t ends. A transaction that asks for READ COMMITTED by name reads alike on either pool, so a
// test that runs the code under test on this one fails once the name is taken away, which on the
// server's own default, READ COMMITTED, it would not.
func RepeatableReadByDefault(t testing.TB, st *store.Store) *pgxpool.Pool {
	t.Helper()
	config := st.Pool.Config()
	config.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a REPEATABLE READ pool: %v", err)
	}
	t.Cleanup(pool.Close)
	var level string
	if err := pool.QueryRow(context.Background(), `show transaction_isolation`).Scan(&level); err != nil || level != "repeatable read" {
		t.Fatalf("the REPEATABLE READ pool's transactions run at %q, %v; want repeatable read, or the test that uses it proves nothing", level, err)
	}
	return pool
}

// PerPodLoginSchema applies by hand the one statement the release after this one migrates:
// dropping launcher_credentials_live_subject, 0015's one-live-credential-per-subject index,
// which migration 0029 deliberately leaves in place so that a roll of the broker serves the
// previous generation and this one against one database (0029's own comment). Until it is
// dropped a subject holds one live credential whatever its pod, which is what this release
// ships; a test that drives the per-pod machine login calls this first, so it runs against the
// schema the next release leaves, which enroll.Service.IssueTokenLoginTx reads for itself.
// It performs this schema change as administrator, leaving st on its serving login.
func PerPodLoginSchema(t testing.TB, st *store.Store) {
	t.Helper()
	if _, err := AdminPool(t, st.Pool).Exec(context.Background(), `drop index if exists launcher_credentials_live_subject`); err != nil {
		t.Fatalf("drop launcher_credentials_live_subject: %v", err)
	}
}

// Fixture names three authenticated capabilities on one administrator-owned
// database. Empty returns this form for migration and missing-schema tests.
type Fixture struct {
	AdminURL     string
	MigrationURL string
	ServingURL   string
}

// Empty prepares fixed roles and the database/schema ACL boundary but applies no
// migration. A caller migrates MigrationURL explicitly, never ServingURL.
func Empty(t testing.TB, params ...string) Fixture {
	t.Helper()
	raw := serverURL(t)
	conn, err := connectFixtureAdmin(context.Background(), controlURL(t, raw))
	if err != nil {
		t.Fatalf("connect to prepare empty fixture roles: %v", err)
	}
	release, err := takeTemplateLock(conn)
	if err == nil {
		err = prepareFixedRoles(context.Background(), conn)
		if releaseErr := release(context.Background()); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}
	conn.Close(context.Background())
	if err != nil {
		t.Fatalf("prepare empty fixture roles: %v", err)
	}
	return newFixture(t, "", params...)
}

// AdminURL returns explicit administrator capability on an existing fixture.
func AdminURL(t testing.TB, servingURL string) string {
	t.Helper()
	return fixtureFor(t, servingURL).AdminURL
}

// MigrationURL returns the dedicated migration LOGIN for an existing fixture.
// Open it with store.OpenPreparedMigrations before calling MigrateAll.
func MigrationURL(t testing.TB, servingURL string) string {
	t.Helper()
	return fixtureFor(t, servingURL).MigrationURL
}

// AdminPool opens an administrator pool on servingPool's own fixture database.
// The production Store and its serving pool remain unchanged.
func AdminPool(t testing.TB, servingPool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	pool, err := testpool.NewPool(context.Background(), AdminURL(t, servingPool.Config().ConnString()))
	if err != nil {
		t.Fatalf("open the fixture administrator pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

var fixtures sync.Map

func fixtureKey(t testing.TB, raw string) string {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatal("the fixture connection string does not parse")
	}
	return fmt.Sprintf("%s:%d/%s", cfg.ConnConfig.Host, cfg.ConnConfig.Port, cfg.ConnConfig.Database)
}

func fixtureFor(t testing.TB, raw string) Fixture {
	t.Helper()
	f, ok := fixtures.Load(fixtureKey(t, raw))
	if !ok {
		t.Fatal("the database was not created by storetest.URL, Open or Empty")
	}
	return f.(Fixture)
}

func controlURL(t testing.TB, raw string) string {
	t.Helper()
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal(DatabaseURLEnv + " does not parse")
	}
	return testdb.DatabaseURL(*server, lockDatabase)
}

func newFixture(t testing.TB, from string, params ...string) Fixture {
	t.Helper()
	set := []string{"search_path=" + testSchema}
	for _, param := range params {
		if _, err := url.ParseQuery(param); err != nil {
			t.Fatalf("connection parameter %q: %v", param, err)
		}
		set = append(set, param)
	}
	return prepareFixture(t, adminPool(t).DatabaseOn(t, from, "broker_test", set...), from == "")
}

func prepareFixture(t testing.TB, adminURL string, empty bool) Fixture {
	t.Helper()
	f := Fixture{AdminURL: adminURL}
	admin, err := connectFixtureAdmin(context.Background(), f.AdminURL)
	if err != nil {
		t.Fatalf("connect to prepare the fixture: %v", err)
	}
	defer admin.Close(context.Background())
	database := admin.Config().Database
	for _, migration := range []bool{true, false} {
		prefix := "broker_serving"
		if migration {
			prefix = "broker_migrate"
		}
		login, password, err := createFixtureLogin(context.Background(), admin, prefix, migration)
		if err != nil {
			t.Fatal(err)
		}
		// Pools registered by callers close first. Remove only this LOGIN's ACLs
		// before dropping it; shared fixed roles are never dropped or altered.
		t.Cleanup(func() {
			conn, err := connectFixtureAdmin(context.Background(), f.AdminURL)
			if err != nil {
				t.Errorf("connect to remove fixture LOGIN %s: %v", login, err)
				return
			}
			defer conn.Close(context.Background())
			if err := dropFixtureLogin(context.Background(), conn, database, login); err != nil {
				t.Error(err)
			}
		})
		raw := loginURL(f.AdminURL, login, password)
		if migration {
			f.MigrationURL = raw
			if err := prepareDatabase(context.Background(), admin, database, login, empty); err != nil {
				t.Fatal(err)
			}
		} else {
			f.ServingURL = raw
		}
	}
	key := fixtureKey(t, f.ServingURL)
	fixtures.Store(key, f)
	t.Cleanup(func() { fixtures.Delete(key) })
	return f
}

func connectFixtureAdmin(ctx context.Context, raw string) (*pgx.Conn, error) {
	config, err := pgxpool.ParseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("the fixture administrator connection string does not parse")
	}
	return pgx.ConnectConfig(ctx, config.ConnConfig)
}

func loginURL(raw, login, password string) string {
	parsed, _ := url.Parse(raw)
	parsed.User = url.UserPassword(login, password)
	// Query credentials override userinfo in pgx. Replace both forms, without
	// re-encoding unrelated pairs (notably options containing escaped spaces).
	return testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"),
		"user="+url.QueryEscape(login), "password="+url.QueryEscape(password))
}

func createFixtureLogin(ctx context.Context, conn *pgx.Conn, prefix string, migration bool) (string, string, error) {
	name, err := testdb.NewDatabaseName(prefix)
	if err != nil {
		return "", "", err
	}
	password := rand.Text()
	role, inherit := "cipher_serving", "true"
	if migration {
		role, inherit = "cipher_migrate", "false"
	}
	if _, err := conn.Exec(ctx, "create role "+pgx.Identifier{name}.Sanitize()+" login password '"+password+"'"); err != nil {
		return "", "", fmt.Errorf("create fixture LOGIN %s: %w", name, err)
	}
	if _, err := conn.Exec(ctx, "grant "+pgx.Identifier{role}.Sanitize()+" to "+pgx.Identifier{name}.Sanitize()+
		" with inherit "+inherit+", set true, admin false"); err != nil {
		_, cleanupErr := conn.Exec(ctx, "drop role "+pgx.Identifier{name}.Sanitize())
		return "", "", errors.Join(fmt.Errorf("grant fixture LOGIN %s its role: %w", name, err), cleanupErr)
	}
	return name, password, nil
}

func dropFixtureLogin(ctx context.Context, conn *pgx.Conn, database, login string) error {
	if _, err := conn.Exec(ctx, "revoke all on database "+pgx.Identifier{database}.Sanitize()+" from "+pgx.Identifier{login}.Sanitize()); err != nil {
		return fmt.Errorf("remove fixture LOGIN %s database ACL: %w", login, err)
	}
	if _, err := conn.Exec(ctx, "drop role "+pgx.Identifier{login}.Sanitize()); err != nil {
		return fmt.Errorf("drop fixture LOGIN %s: %w", login, err)
	}
	return nil
}

func prepareDatabase(ctx context.Context, conn *pgx.Conn, database, login string, empty bool) error {
	policy, err := store.DatabaseRightsPolicy()
	if err != nil {
		return err
	}
	schema := pgx.Identifier{testSchema}.Sanitize()
	db := pgx.Identifier{database}.Sanitize()
	statements := []string{}
	if empty {
		statements = append(statements, "create schema "+schema)
	}
	statements = append(statements,
		"revoke all on schema public from public",
		"revoke all on schema "+schema+" from public",
		"revoke all on database "+db+" from public",
		"grant "+strings.Join(policy.Schema.Migration, ",")+" on schema "+schema+" to "+pgx.Identifier{policy.MigrationRole}.Sanitize(),
		"grant "+strings.Join(policy.Schema.Serving, ",")+" on schema "+schema+" to "+pgx.Identifier{policy.ServingRole}.Sanitize(),
		"grant "+strings.Join(policy.Database.Migration, ",")+" on database "+db+" to "+pgx.Identifier{policy.MigrationRole}.Sanitize()+","+pgx.Identifier{login}.Sanitize(),
		"grant "+strings.Join(policy.Database.Serving, ",")+" on database "+db+" to "+pgx.Identifier{policy.ServingRole}.Sanitize())
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("prepare fixture database boundary: %w", err)
		}
	}
	return nil
}

// prepareFixedRoles runs only while the caller holds the server's template lock.
// Existing unsafe roles are defects, never repaired as a side effect of a test.
func prepareFixedRoles(ctx context.Context, conn *pgx.Conn) error {
	policy, err := store.DatabaseRightsPolicy()
	if err != nil {
		return err
	}
	for _, name := range []string{policy.MigrationRole, policy.ServingRole} {
		var defect string
		err := conn.QueryRow(ctx, `select concat_ws(', ',
			case when rolcanlogin then 'LOGIN' end,
			case when rolsuper then 'SUPERUSER' end,
			case when rolcreatedb then 'CREATEDB' end,
			case when rolcreaterole then 'CREATEROLE' end,
			case when rolreplication then 'REPLICATION' end,
			case when rolbypassrls then 'BYPASSRLS' end,
			(select 'membership in '||string_agg(pg_get_userbyid(roleid), ', ' order by roleid)
			 from pg_catalog.pg_auth_members where member=r.oid))
			from pg_catalog.pg_roles r where rolname=$1`, name).Scan(&defect)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := conn.Exec(ctx, "create role "+pgx.Identifier{name}.Sanitize()+" nologin"); err != nil {
				return fmt.Errorf("create fixed role %s: %w", name, err)
			}
		} else if err != nil {
			return fmt.Errorf("inspect fixed role %s: %w", name, err)
		} else if defect != "" {
			return fmt.Errorf("fixed role %s is unsafe: %s", name, defect)
		}
	}
	return nil
}

// Querier is what AwaitLockWaiters and LockWaitersBehind read through: a pool, or a connection of
// its own when the pool's connections may all be waiting.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// AwaitLockWaiters waits until n backends wait on a lock behind holder's backend and answers their
// pids. It waits through testwait.Until, so its one bound is the test binary's deadline less
// testwait's margin, and a wait that gives up prints the waiters it read last. A backend counts
// when pg_blocking_pids names holder's backend for it, or a backend already counted: a second
// waiter for one row waits on the first waiter's tuple lock, and pg_blocking_pids names only that
// first waiter, never the holder. pg_blocking_pids reads the lock manager's queue, as pg_locks
// does (lockwaittest.Waiting, whose package comment says why not from the wait event). Waiters
// behind other holders, in other tests on the same server, never count.
func AwaitLockWaiters(t *testing.T, q Querier, holder pgx.Tx, n int) []uint32 {
	t.Helper()
	pid := holder.Conn().PgConn().PID()
	waiting := testwait.Until(t, fmt.Sprintf("%d backends to wait on a lock behind %d", n, pid), func() ([]int32, bool) {
		waiting := LockWaitersBehind(t, q, pid)
		return waiting, len(waiting) >= n
	})
	pids := make([]uint32, len(waiting))
	for i, w := range waiting {
		pids[i] = uint32(w)
	}
	return pids
}

// LockWaitersBehind is every backend that waits on a lock behind pid's backend, read once and in
// pid order: one waiting on a lock pid's backend holds, or on one a backend already counted holds
// or is ahead of it for, as AwaitLockWaiters counts them. It is the read AwaitLockWaiters polls,
// for a test whose other way out is the waiter returning, which AwaitLockWaiters would not see: it
// waits for its waiters through testwait.Until until the shared wait's bound.
func LockWaitersBehind(t testing.TB, q Querier, pid uint32) []int32 {
	t.Helper()
	ctx := t.Context()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end)
		defer cancel()
	}
	var waiting []int32
	if err := q.QueryRow(ctx, `with recursive waiting(pid) as (
			select pid from pg_stat_activity where $1 = any(pg_blocking_pids(pid))
			union
			select a.pid from pg_stat_activity a, waiting w where w.pid = any(pg_blocking_pids(a.pid))
		)
		select coalesce(array_agg(pid order by pid), '{}') from waiting`, int32(pid)).Scan(&waiting); err != nil {
		t.Fatalf("read the backends waiting behind %d: %v", pid, err)
	}
	return waiting
}

// Exec tampers as administrator on the broker's database: $1 is the record id wherever a
// statement names it, and an update must change exactly one row.
func Exec(statements ...string) func(t testing.TB, st *store.Store, recordID string) {
	return func(t testing.TB, st *store.Store, recordID string) {
		t.Helper()
		admin := AdminPool(t, st.Pool)
		for _, statement := range statements {
			var args []any
			if strings.Contains(statement, "$1") {
				args = []any{recordID}
			}
			tag, err := admin.Exec(context.Background(), statement, args...)
			if err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
			if strings.HasPrefix(statement, "update") && tag.RowsAffected() != 1 {
				t.Fatalf("%s changed %d rows, want 1", statement, tag.RowsAffected())
			}
		}
	}
}

// ForgeRequestSignature writes a copy of record recordID whose embedded request object carries an
// altered signature, under the id its own body hashes to (the append-only trigger refuses updates,
// not inserts), with an approved event by the record's own approver, and returns the copy's id.
// Every link of that chain but the requester's signature holds, so only the request object's
// re-verification can refuse it. The forged rows are inserted as administrator.
func ForgeRequestSignature(t testing.TB, st *store.Store, recordID string) string {
	t.Helper()
	body, kind := readRecord(t, st, recordID)
	parts := strings.Split(body.Request, ".")
	if len(parts) != 3 {
		t.Fatalf("request object has %d parts, want 3", len(parts))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(signature) == 0 {
		t.Fatalf("decode request object signature: %v", err)
	}
	signature[0] ^= 0xff
	parts[2] = base64.RawURLEncoding.EncodeToString(signature)
	body.Request = strings.Join(parts, ".")
	return insertApprovedCopy(t, AdminPool(t, st.Pool), recordID, body, kind)
}

// CopyAsOtherKind writes a copy of record recordID under the other record kind ('agent_secret'
// for a 'launcher_credential' record, and the reverse), its body differing only in an expiry one
// second later so it hashes to an id of its own, with an approved event by the record's own
// approver, and returns the copy's id. Every link of that chain holds but the kind, so only a
// chain verifier's scope to its own kind can refuse it. The copy is inserted as administrator.
func CopyAsOtherKind(t testing.TB, st *store.Store, recordID string) string {
	t.Helper()
	body, kind := readRecord(t, st, recordID)
	body.ExpiresAt = body.ExpiresAt.Add(time.Second)
	other := "agent_secret"
	if kind == other {
		other = "launcher_credential"
	}
	return insertApprovedCopy(t, AdminPool(t, st.Pool), recordID, body, other)
}

func readRecord(t testing.TB, st *store.Store, recordID string) (record.Body, string) {
	t.Helper()
	var canonical, kind string
	if err := st.Pool.QueryRow(context.Background(), `select body, kind from credential_requests where id=$1`, recordID).Scan(&canonical, &kind); err != nil {
		t.Fatalf("read record %s: %v", recordID, err)
	}
	body, err := record.ParseBody(canonical)
	if err != nil {
		t.Fatalf("parse record %s: %v", recordID, err)
	}
	return body, kind
}

// insertApprovedCopy writes body as a record of kind through the administrator pool, under the id
// it hashes to, its other columns copied from recordID, with an approved event by the body's
// approver, and returns the copy's id.
func insertApprovedCopy(t testing.TB, admin *pgxpool.Pool, recordID string, body record.Body, kind string) string {
	t.Helper()
	ctx := context.Background()
	copyID := body.ID()
	if _, err := admin.Exec(ctx, `insert into credential_requests (id, body, kind, approver, enrollment_id, code, created_at, expires_at)
		select $2, $3, $4, approver, enrollment_id, code, created_at, expires_at from credential_requests where id=$1`,
		recordID, copyID, body.Canonical(), kind); err != nil {
		t.Fatalf("insert record copy: %v", err)
	}
	if _, err := admin.Exec(ctx, `insert into credential_request_events (record_id, event, login, actor) values ($1, 'approved', $2, $3)`,
		copyID, body.Approver, record.HumanActor(body.Approver)); err != nil {
		t.Fatalf("insert record copy's approval: %v", err)
	}
	return copyID
}
