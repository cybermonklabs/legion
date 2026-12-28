package storetest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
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
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testservicetiming"
)

const DatabaseURLEnv = "BROKER_TEST_DATABASE_URL"

func serverURL(t testing.TB) string {
	t.Helper()
	return testdb.WithConnectDeadline(t, rawServerURL(t))
}

func rawServerURL(t testing.TB) string {
	t.Helper()
	raw := os.Getenv(DatabaseURLEnv)
	if raw == "" {
		testdb.SkipOutsideCI(t, "%s must be set to run Postgres-backed broker tests", DatabaseURLEnv)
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

const testSchema = "broker_test"

var templates sync.Map

const templateLockKey = "envoy broker storetest template"

const lockDatabase = "postgres"

func template(t testing.TB, raw string) string {
	t.Helper()
	resolved := resolveTemplate(raw)
	if resolved.err != nil {
		t.Fatalf("broker test template database: %v", resolved.err)
	}
	return resolved.name
}

type resolvedTemplate struct {
	name string
	made bool
	err  error
}

// resolveTemplate answers the template on raw's server that URL clones, through the one entry
// per server and binary (templates) that template and MakeTemplate both read: the first call
// makes or finds the template, and every later call answers what that call did.
func resolveTemplate(raw string) resolvedTemplate {
	entry, _ := templates.LoadOrStore(testdb.ServerKey(raw), sync.OnceValue(func() resolvedTemplate {
		began := time.Now()
		name, made, err := makeTemplate(raw)
		if err != nil {
			return resolvedTemplate{err: err}
		}
		return resolvedTemplate{name: name, made: made, err: testservicetiming.Template(time.Since(began), testdb.Endpoint(raw))}
	}))
	return entry.(func() resolvedTemplate)()
}

// MakeTemplate resolves, before a binary's tests, the template that Open and URL clone, through
// the entry they read (resolveTemplate), so that the first test that opens a broker store finds
// it ready and does not pay for its build: a TestMain calls it before m.Run. It writes one line
// to stderr: `broker storetest: template <name> made in <d>`, `... found in <d>` where the server
// already held it, or `broker storetest: template could not be made after <d>: <error>`. A
// template that could not be made does not stop the run: its entry keeps the error, and each test
// that opens a broker store fails with it. It makes nothing where DatabaseURLEnv is unset, for
// which Open skips or fails each test, or where the command line names -test.list, under which
// m.Run lists the tests and runs none.
func MakeTemplate() {
	raw := os.Getenv(DatabaseURLEnv)
	if raw == "" {
		return
	}
	if !flag.Parsed() {
		flag.Parse()
	}
	if list := flag.Lookup("test.list"); list != nil && list.Value.String() != "" {
		return
	}
	began := time.Now()
	resolved := resolveTemplate(raw)
	took := time.Since(began).Round(time.Millisecond)
	switch {
	case resolved.err != nil:
		fmt.Fprintf(os.Stderr, "broker storetest: template could not be made after %s: %v\n", took, resolved.err)
	case resolved.made:
		fmt.Fprintf(os.Stderr, "broker storetest: template %s made in %s\n", resolved.name, took)
	default:
		fmt.Fprintf(os.Stderr, "broker storetest: template %s found in %s\n", resolved.name, took)
	}
}

func loginKey(login string) string {
	sum := sha256.Sum256([]byte(login))
	return hex.EncodeToString(sum[:6])
}

func makeTemplate(raw string) (string, bool, error) {
	digest, err := store.MigrationsDigest()
	if err != nil {
		return "", false, err
	}
	server, err := url.Parse(raw)
	if err != nil {
		return "", false, fmt.Errorf("%s does not parse", DatabaseURLEnv)
	}
	ctx := context.Background()
	if end, bounded := testwait.MainGiveUpAt(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end)
		defer cancel()
	}
	conn, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, lockDatabase))
	if err != nil {
		return "", false, fmt.Errorf("connect to the %s database of the template's server: %w", lockDatabase, err)
	}
	defer conn.Close(ctx)
	var login string
	if err := conn.QueryRow(ctx, "select current_user").Scan(&login); err != nil {
		return "", false, fmt.Errorf("read the login of the template's server: %w", err)
	}
	key := loginKey(login)
	name := "broker_template_" + digest[:16] + "_" + key
	builds := "broker_template_build_" + key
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
	if found, err := find(); err != nil || found != "" {
		return found, false, err
	}
	if err := takeTemplateLock(conn); err != nil {
		return "", false, err
	}
	if found, err := find(); err != nil || found != "" {
		return found, false, err
	}
	drop := func(database string) error {
		_, err := conn.Exec(ctx, "drop database if exists "+pgx.Identifier{database}.Sanitize()+" with (force)")
		return err
	}
	if err := drop(name); err != nil {
		return "", false, fmt.Errorf("drop the invalid template %s: %w", name, err)
	}
	rows, err := conn.Query(ctx, `select datname from pg_database
		where datdba = (select oid from pg_roles where rolname = current_user) and starts_with(datname, $1)`, builds+"_")
	if err != nil {
		return "", false, fmt.Errorf("list unfinished template builds: %w", err)
	}
	leftovers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", false, fmt.Errorf("list unfinished template builds: %w", err)
	}
	for _, leftover := range leftovers {
		if err := testdb.Drop(ctx, conn, leftover); err != nil {
			return "", false, fmt.Errorf("drop the unfinished template build %s: %w", leftover, err)
		}
	}
	build, err := testdb.NewDatabaseName(builds)
	if err != nil {
		return "", false, err
	}
	if _, err := conn.Exec(ctx, "create database "+build+" strategy file_copy"); err != nil {
		return "", false, fmt.Errorf("create the template build: %w", err)
	}
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(build)); err != nil {
		return "", false, fmt.Errorf("turn JIT off in the template build: %w", err)
	}
	if err := migrateTemplate(ctx, server, build); err != nil {
		return "", false, err
	}
	for _, statement := range []string{
		"select pg_terminate_backend(pid) from pg_stat_activity where datname = '" + build + "' and pid <> pg_backend_pid() and backend_type = 'client backend'",
		"alter database " + build + " with allow_connections false",
		"alter database " + build + " rename to " + name,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return "", false, fmt.Errorf("finish the template (%s): %w; %s", statement, err, finishFailure(ctx, conn, build, err))
		}
	}
	return name, true, nil
}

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

var templateLockWait = fmt.Sprintf("the template lock (session advisory lock hashtext('%s') on the server's %s database)", templateLockKey, lockDatabase)

func takeTemplateLock(conn *pgx.Conn) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	taken := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, "select pg_advisory_lock(hashtext($1))", templateLockKey)
		taken <- err
	}()
	err, gaveUp := testwait.ReceiveInHelper("storetest", templateLockWait, taken)
	if gaveUp != nil {
		cancel()
		<-taken
		return gaveUp
	}
	if err != nil {
		return fmt.Errorf("take the template lock: %w", err)
	}
	return nil
}

func migrateTemplate(ctx context.Context, server *url.URL, build string) error {
	conn, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, build))
	if err != nil {
		return fmt.Errorf("connect to the template build: %w", err)
	}
	_, err = conn.Exec(ctx, "create schema "+testSchema)
	conn.Close(ctx)
	if err != nil {
		return fmt.Errorf("create the template's schema: %w", err)
	}
	st, err := store.Open(ctx, testdb.DatabaseURL(*server, build, "search_path="+testSchema))
	if err != nil {
		return fmt.Errorf("open the template build: %w", err)
	}
	defer st.Close()
	st.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.MainGiveUpAt()))
	if err := st.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate the template build: %w", err)
	}
	return nil
}

func URL(t testing.TB, params ...string) string {
	t.Helper()
	raw := serverURL(t)
	set := []string{"search_path=" + testSchema}
	for _, param := range params {
		if _, err := url.ParseQuery(param); err != nil {
			t.Fatalf("connection parameter %q: %v", param, err)
		}
		set = append(set, param)
	}
	name := template(t, raw)
	return adminPool(t).DatabaseOn(t, name, "broker_test", set...)
}

func Open(t testing.TB, params ...string) *store.Store {
	t.Helper()
	st, err := store.Open(testwait.Context(t), URL(t, params...))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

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

func DatabaseURL(t testing.TB) string {
	t.Helper()
	return adminPool(t).DatabaseOn(t, "", "broker_test")
}

type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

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

func Exec(statements ...string) func(t testing.TB, st *store.Store, recordID string) {
	return func(t testing.TB, st *store.Store, recordID string) {
		t.Helper()
		for _, statement := range statements {
			var args []any
			if strings.Contains(statement, "$1") {
				args = []any{recordID}
			}
			tag, err := st.Pool.Exec(context.Background(), statement, args...)
			if err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
			if strings.HasPrefix(statement, "update") && tag.RowsAffected() != 1 {
				t.Fatalf("%s changed %d rows, want 1", statement, tag.RowsAffected())
			}
		}
	}
}

func RejectRevisions(t testing.TB, st *store.Store) {
	t.Helper()
	if _, err := st.Pool.Exec(context.Background(), `create function reject_revision() returns trigger language plpgsql as $$ begin raise exception 'fixture insert refused'; end $$;
		create trigger reject_revision before insert on policy_revisions for each row execute function reject_revision()`); err != nil {
		t.Fatalf("refuse every policy revision insert: %v", err)
	}
}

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
	return insertApprovedCopy(t, st, recordID, body, kind)
}

func CopyAsOtherKind(t testing.TB, st *store.Store, recordID string) string {
	t.Helper()
	body, kind := readRecord(t, st, recordID)
	body.ExpiresAt = body.ExpiresAt.Add(time.Second)
	other := "agent_secret"
	if kind == other {
		other = "launcher_credential"
	}
	return insertApprovedCopy(t, st, recordID, body, other)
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

func insertApprovedCopy(t testing.TB, st *store.Store, recordID string, body record.Body, kind string) string {
	t.Helper()
	ctx := context.Background()
	copyID := body.ID()
	if _, err := st.Pool.Exec(ctx, `insert into credential_requests (id, body, kind, approver, enrollment_id, code, created_at, expires_at)
		select $2, $3, $4, approver, enrollment_id, code, created_at, expires_at from credential_requests where id=$1`,
		recordID, copyID, body.Canonical(), kind); err != nil {
		t.Fatalf("insert record copy: %v", err)
	}
	if _, err := st.Pool.Exec(ctx, `insert into credential_request_events (record_id, event, login, actor) values ($1, 'approved', $2, $3)`,
		copyID, body.Approver, record.HumanActor(body.Approver)); err != nil {
		t.Fatalf("insert record copy's approval: %v", err)
	}
	return copyID
}
