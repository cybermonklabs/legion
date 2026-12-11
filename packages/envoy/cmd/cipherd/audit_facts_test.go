package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// backfillRun is one finished run of the binary's audit-facts backfill: its exit and what it wrote.
type backfillRun struct {
	exit           int
	stdout, stderr string
}

// backfillCommand is binary's audit-facts backfill, with args after its two words, on databaseURL
// and with only the database setting beside serving settings no broker could start on
// (migrationCommand), and env added.
func backfillCommand(t *testing.T, binary, databaseURL string, args []string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := migrationCommand(t, binary, databaseURL, append([]string{auditFactsCommand, auditFactsBackfillCommand}, args...)...)
	cmd.Env = append(cmd.Env, env...)
	return cmd
}

// runBackfill runs cmd to its end and answers what it did.
func runBackfill(t *testing.T, cmd *exec.Cmd) backfillRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	run := backfillRun{exit: exitCodeOf(t, cmd.Run()), stdout: stdout.String(), stderr: stderr.String()}
	t.Logf("audit-facts backfill exited %d; stdout %q; stderr %q", run.exit, run.stdout, run.stderr)
	return run
}

// receipt is the one receipt run wrote, failing t unless standard output holds exactly one JSON
// line of backfillReceipt's fields and no other.
func (run backfillRun) receipt(t *testing.T, what string) backfillReceipt {
	t.Helper()
	if strings.Count(run.stdout, "\n") != 1 || !strings.HasSuffix(run.stdout, "\n") {
		t.Fatalf("%s wrote %q to standard output; want one receipt line", what, run.stdout)
	}
	decoder := json.NewDecoder(strings.NewReader(run.stdout))
	decoder.DisallowUnknownFields()
	var receipt backfillReceipt
	if err := decoder.Decode(&receipt); err != nil {
		t.Fatalf("%s's receipt %q: %v", what, run.stdout, err)
	}
	if receipt.CheckedAt.Location() != time.UTC || receipt.CheckedAt.IsZero() {
		t.Errorf("%s's receipt was checked at %s; want a UTC time", what, receipt.CheckedAt)
	}
	return receipt
}

// completed fails t unless run exited 0 with nothing on standard error and a receipt that is
// complete, counts inserted rows, found none missing under generation, names this build's
// migration digest, and signed in as login while running as cipher_migrate.
func (run backfillRun) completed(t *testing.T, what string, inserted int64, generation uuid.UUID, login string) {
	t.Helper()
	receipt := run.receipt(t, what)
	digest, err := store.MigrationsDigest()
	if err != nil {
		t.Fatal(err)
	}
	if run.exit != exitBackfillComplete || run.stderr != "" || !receipt.Complete || receipt.Inserted != inserted ||
		receipt.Remaining == nil || *receipt.Remaining != 0 || receipt.SourceGeneration != generation.String() ||
		receipt.SchemaDigest != digest || receipt.SessionUser != login || receipt.CurrentUser != "cipher_migrate" {
		t.Errorf("%s exited %d with %+v and stderr %q; want exit 0, complete, %d inserted, 0 remaining under %s and %s, as %s, and nothing on standard error",
			what, run.exit, receipt, run.stderr, inserted, generation, digest, login)
	}
}

// failed fails t unless run exited 1 with one line on standard error and a receipt that is not
// complete, counts inserted rows, and holds no remaining count and no generation, and answers the
// receipt.
func (run backfillRun) failed(t *testing.T, what string, inserted int64) backfillReceipt {
	t.Helper()
	receipt := run.receipt(t, what)
	if run.exit != exitBackfillFailed || receipt.Complete || receipt.Inserted != inserted || receipt.Remaining != nil || receipt.SourceGeneration != "" ||
		strings.Count(run.stderr, "\n") != 1 || !strings.HasSuffix(run.stderr, "\n") {
		t.Errorf("%s exited %d with %+v and stderr %q; want exit 1, not complete, %d inserted, no remaining count and one line naming why",
			what, run.exit, receipt, run.stderr, inserted)
	}
	return receipt
}

// usage fails t unless run exited 2 with nothing on standard output and one line on standard
// error.
func (run backfillRun) usage(t *testing.T, what string) {
	t.Helper()
	if run.exit != exitBackfillUsage || run.stdout != "" || strings.Count(run.stderr, "\n") != 1 || !strings.HasSuffix(run.stderr, "\n") {
		t.Errorf("%s exited %d with stdout %q and stderr %q; want exit 2, no output and one line naming why", what, run.exit, run.stdout, run.stderr)
	}
}

// appendPreviousRelease appends n rows to st's audit table as the previous release's writer did:
// every column but at, facts, xact_id and source_generation named, so facts is SQL NULL and the
// others are the table's defaults.
func appendPreviousRelease(t *testing.T, st *store.Store, n int) {
	t.Helper()
	if _, err := st.Pool.Exec(context.Background(), `insert into audit (kind, actor, detail)
		select 'grant.revoked', 'broker', jsonb_build_object('n', n) from generate_series(1, $1::int) n`, n); err != nil {
		t.Fatal(err)
	}
}

// backfilledAt is each audit_facts_backfill row's freeze time, by its audit row's id.
func backfilledAt(t *testing.T, st *store.Store) map[int64]time.Time {
	t.Helper()
	rows, err := st.Pool.Query(context.Background(), `select audit_id, frozen_at from audit_facts_backfill`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	frozen := map[int64]time.Time{}
	for rows.Next() {
		var id int64
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			t.Fatal(err)
		}
		frozen[id] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return frozen
}

// keptFrozen fails t unless after holds every row of before at its freeze time.
func keptFrozen(t *testing.T, what string, before, after map[int64]time.Time) {
	t.Helper()
	for id, at := range before {
		if got, ok := after[id]; !ok || !got.Equal(at) {
			t.Errorf("%s: audit row %d's backfilled facts were frozen at %s and now read %s (held %t); want them kept", what, id, at, got, ok)
		}
	}
}

// activeAndLogin reads the active generation and the LOGIN of the migration connection.
func activeAndLogin(t *testing.T, st *store.Store, migrationURL string) (uuid.UUID, string) {
	t.Helper()
	var active uuid.UUID
	if err := st.Pool.QueryRow(context.Background(), `select active from audit_generation_registry`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(migrationURL)
	if err != nil {
		t.Fatal("the migration URL does not parse")
	}
	return active, config.ConnConfig.User
}

// TestBackfillDoesNotRequireServingConfiguration drives the binary's `audit-facts backfill` with
// only BROKER_DATABASE_URL set beside serving settings no broker could start on: 2, with nothing
// on standard output, for an argument after `backfill`; 1, with an incomplete receipt and no
// remaining count, for invalid database configuration, an unreachable database and an unmigrated
// database, which it leaves unmigrated; and 0 with a complete
// receipt for three rows the previous release appended with no facts, which it inserts and
// counts, and again with nothing inserted. It never serves.
func TestBackfillDoesNotRequireServingConfiguration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binary := buildBroker(t)
	databaseURL := storetest.URL(t)
	migrationURL := storetest.MigrationURL(t, databaseURL)
	st, err := store.Open(ctx, storetest.AdminURL(t, databaseURL))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	appendPreviousRelease(t, st, 3)
	active, login := activeAndLogin(t, st, migrationURL)

	runBackfill(t, backfillCommand(t, binary, databaseURL, []string{"extra"})).usage(t, "backfill with an argument")
	runBackfill(t, backfillCommand(t, binary, "", nil)).failed(t, "backfill with no BROKER_DATABASE_URL", 0)
	runBackfill(t, backfillCommand(t, binary, "not-a-postgres-dsn", nil)).failed(t, "backfill with a BROKER_DATABASE_URL that does not parse", 0)
	unreachable := runBackfill(t, backfillCommand(t, binary, "postgres://broker@127.0.0.1:1/broker?sslmode=disable&connect_timeout=5", nil))
	if receipt := unreachable.failed(t, "backfill against a database it cannot reach", 0); receipt.SchemaDigest != "" || receipt.SessionUser != "" {
		t.Errorf("the unreachable database's receipt %+v names a digest or a login it never read", receipt)
	}

	unmigrated := storetest.Empty(t)
	unmigratedRun := runBackfill(t, backfillCommand(t, binary, unmigrated.MigrationURL, nil))
	if receipt := unmigratedRun.failed(t, "backfill of a database nothing has migrated", 0); receipt.SchemaDigest != "" || !strings.Contains(unmigratedRun.stderr, "unsupported or missing schema") {
		t.Errorf("the unmigrated database's run wrote %+v and %q; want no digest and its refusal of the schema", receipt, unmigratedRun.stderr)
	}
	conn, err := pgx.Connect(ctx, unmigrated.AdminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var migrated bool
	if err := conn.QueryRow(ctx, `select to_regclass('broker_schema_migrations') is not null or to_regclass('audit') is not null`).Scan(&migrated); err != nil || migrated {
		t.Errorf("the refused run migrated the database (%t, %v); want it left as it was", migrated, err)
	}

	first := runBackfill(t, backfillCommand(t, binary, migrationURL, nil))
	first.completed(t, "the first pass", 3, active, login)
	if strings.Contains(first.stdout+first.stderr, "broker listening") {
		t.Errorf("audit-facts backfill started serving: %s", first.stderr)
	}
	if frozen := backfilledAt(t, st); len(frozen) != 3 {
		t.Errorf("audit_facts_backfill holds %d rows after the pass; want the three rows with no facts", len(frozen))
	}
	runBackfill(t, backfillCommand(t, binary, migrationURL, nil)).completed(t, "a pass with nothing left", 0, active, login)

	// Database exception text can contain caller values. Keep the SQLSTATE, not that text.
	appendPreviousRelease(t, st, 1)
	const privateText = "signed-caller-text-not-for-a-diagnostic"
	for _, statement := range []string{
		`create schema backfill_test; create function backfill_test.private_error() returns trigger language plpgsql as $$
		begin raise exception '` + privateText + `'; end $$`,
		`create trigger backfill_private_error before insert on audit_facts_backfill
			for each row execute function backfill_test.private_error()`,
	} {
		if _, err := st.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	private := runBackfill(t, backfillCommand(t, binary, migrationURL, nil))
	private.failed(t, "a database exception containing caller text", 0)
	if strings.Contains(private.stdout+private.stderr, privateText) || !strings.Contains(private.stderr, "SQLSTATE P0001") {
		t.Errorf("database diagnostics exposed caller text or lost the SQLSTATE: %q", private.stderr)
	}
	for _, statement := range []string{`drop trigger backfill_private_error on audit_facts_backfill`, `drop schema backfill_test cascade`} {
		if _, err := st.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	runBackfill(t, backfillCommand(t, binary, migrationURL, nil)).completed(t, "retry after a failed batch", 1, active, login)
}

// backfillFixtureRights is what the restricted fixture login holds on the test's database, each a
// format of the schema and the login: the serving rights the audit expansion's inventory gives
// (store's audit_rights_test.go, servingInventory), the tables the grant log's join reads, and the
// read of broker_schema_migrations the backfill's schema check takes. It holds no INSERT on
// audit_facts_backfill, which only the migrations' login holds. It names no role a later role
// split will grant.
var backfillFixtureRights = []string{
	"grant usage on schema %[1]s to %[2]s",
	"grant insert, select on audit to %[2]s",
	"grant usage on sequence audit_id_seq to %[2]s",
	"grant select on audit_generations to %[2]s",
	"grant select, update on audit_export_cursor to %[2]s",
	"grant select on audit_facts_backfill to %[2]s",
	"grant execute on function audit_at(), audit_source_generation() to %[2]s",
	"grant execute on function audit_projection_spans_v1(xid8, text, uuid, uuid, uuid, text, jsonb, jsonb) to %[2]s",
	"grant select on enrollments, launcher_credentials, requests, request_secrets to %[2]s",
	"grant select on broker_schema_migrations to %[2]s",
}

// restrictedLogin makes a login of the test's own on the server of st, with a random password,
// grants it backfillFixtureRights on st's database and nothing else, and answers its name, its
// password, and databaseURL as that login with no password in it. When t ends it revokes what it
// granted and drops the login, before the database itself is dropped. Making a login needs
// CREATEROLE, which CI's server login holds; elsewhere a server login without it skips t
// (testdb.SkipOutsideCI).
func restrictedLogin(t *testing.T, st *store.Store, databaseURL string) (role, password, loginURL string) {
	t.Helper()
	ctx := context.Background()
	random := func(n int) string {
		b := make([]byte, n)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		return hex.EncodeToString(b)
	}
	role = "broker_backfill_" + random(8)
	password = random(16)
	if _, err := st.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			testdb.SkipOutsideCI(t, "this server's login cannot make a login to hold the serving rights: %v", err)
		}
		t.Fatalf("create the restricted login %s: %v", role, err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, databaseURL)
		if err != nil {
			t.Errorf("connect to drop the restricted login %s: %v", role, err)
			return
		}
		defer conn.Close(ctx)
		for _, statement := range []string{"drop owned by " + role, "drop role " + role} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	var schema string
	if err := st.Pool.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	statements := []string{"grant " + role + " to current_user", "grant connect on database " + pgx.Identifier{st.Pool.Config().ConnConfig.Database}.Sanitize() + " to " + role}
	for _, grant := range backfillFixtureRights {
		statements = append(statements, fmt.Sprintf(grant, pgx.Identifier{schema}.Sanitize(), role))
	}
	for _, statement := range statements {
		if _, err := st.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database's URL does not parse")
	}
	parsed.User = url.User(role)
	q := parsed.Query()
	q.Del("user")
	q.Del("password")
	parsed.RawQuery = q.Encode()
	return role, password, parsed.String()
}

// TestBackfillRefusesRestrictedFixtureLogin authenticates a LOGIN with serving
// rights and the reads backfill uses, but no SET ROLE cipher_migrate. The prepared
// opener must refuse it before reading a schema digest or inserting a row.
// PGPASSFILE supplies its password; neither the URL nor the diagnostic holds it.
// A wrong password is also refused where the server requires authentication.
// After removing the fixture's schema grant, the migration LOGIN completes.
func TestBackfillRefusesRestrictedFixtureLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binary := buildBroker(t)
	databaseURL := storetest.URL(t)
	migrationURL := storetest.MigrationURL(t, databaseURL)
	adminURL := storetest.AdminURL(t, databaseURL)
	st, err := store.Open(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	appendPreviousRelease(t, st, 2)
	active, login := activeAndLogin(t, st, migrationURL)
	role, password, loginURL := restrictedLogin(t, st, adminURL)
	passfile := writeTempFile(t, "pgpass", []byte("*:*:*:"+role+":"+password+"\n"))

	refused := runBackfill(t, backfillCommand(t, binary, loginURL, nil, "PGPASSFILE="+passfile))
	receipt := refused.failed(t, "the restricted login's pass", 0)
	if receipt.SessionUser != "" || receipt.CurrentUser != "" || receipt.SchemaDigest != "" {
		t.Errorf("the restricted login reached backfill past preflight: %+v", receipt)
	}
	if !strings.Contains(refused.stderr, "cipher migration bootstrap required:") || !strings.Contains(refused.stderr, "cannot SET ROLE cipher_migrate") {
		t.Errorf("the restricted login's run said %q; want the prepared migration authority refusal", refused.stderr)
	}
	if strings.Contains(refused.stdout+refused.stderr, password) {
		t.Error("the restricted login's run wrote its password")
	}
	if frozen := backfilledAt(t, st); len(frozen) != 0 {
		t.Fatalf("the refused run left %d rows in audit_facts_backfill; want none", len(frozen))
	}

	t.Run("a wrong password", func(t *testing.T) {
		wrong := writeTempFile(t, "pgpass", []byte("*:*:*:"+role+":not-"+password+"\n"))
		run := runBackfill(t, backfillCommand(t, binary, loginURL, nil, "PGPASSFILE="+wrong))
		run.failed(t, "the restricted login's pass with a wrong password", 0)
		if strings.Contains(run.stderr, "cannot SET ROLE cipher_migrate") {
			testdb.SkipOutsideCI(t, "the test server signed %s in with a wrong password (its pg_hba trusts the connection), so it cannot show that the passfile's password signed in", role)
		}
		if !strings.Contains(run.stderr, "authentication failed") || strings.Contains(run.stdout+run.stderr, password) {
			t.Errorf("the run with a wrong password said %q; want the sign-in refused, without the password", run.stderr)
		}
	})

	var schema string
	if err := st.Pool.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, "revoke usage on schema "+pgx.Identifier{schema}.Sanitize()+" from "+role); err != nil {
		t.Fatal(err)
	}
	runBackfill(t, backfillCommand(t, binary, migrationURL, nil)).completed(t, "the migrations' login's pass", 2, active, login)
	if frozen := backfilledAt(t, st); len(frozen) != 2 {
		t.Errorf("audit_facts_backfill holds %d rows after the migrations' login's pass; want 2", len(frozen))
	}
}

// TestBackfillCancellationCannotReportCompletion: for SIGINT and for SIGTERM, the previous release
// appends 1,003 rows with no facts, more than one batch reads, and a trigger the test installs on
// its own database holds the insert of the last of them on an advisory lock the test holds, with
// no lock_timeout of its own. The binary's `audit-facts backfill` commits its first batch and then
// waits there. The signal ends the process within five seconds: exit 1, a receipt that is not
// complete, counts the first batch's rows alone and holds no remaining count, and one line naming
// the cancellation. The held batch's backend then ends while the test still holds the lock, so the
// cancellation reached the server and not only the process, and none of the held batch's rows
// commits. The first batch's rows keep their facts and freeze times, and a later pass inserts the
// rest and completes.
func TestBackfillCancellationCannotReportCompletion(t *testing.T) {
	// Not parallel: it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (the process ends within five seconds of the signal).
	binary := buildBroker(t)
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			ctx := context.Background()
			databaseURL := storetest.URL(t)
			migrationURL := storetest.MigrationURL(t, databaseURL)
			st, err := store.Open(ctx, storetest.AdminURL(t, databaseURL))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			const rows = 1003
			appendPreviousRelease(t, st, rows)
			active, login := activeAndLogin(t, st, migrationURL)
			var last int64
			if err := st.Pool.QueryRow(ctx, `select max(id) from audit`).Scan(&last); err != nil {
				t.Fatal(err)
			}
			for _, statement := range []string{
				`create schema backfill_test; create function backfill_test.insert_waits() returns trigger language plpgsql as $$
				begin
					perform set_config('lock_timeout', '0', true);
					perform pg_advisory_xact_lock(7123008);
					return new;
				end $$`,
				fmt.Sprintf(`create trigger backfill_insert_waits before insert on audit_facts_backfill
					for each row when (new.audit_id = %d) execute function backfill_test.insert_waits()`, last),
			} {
				if _, err := st.Pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			holder, err := st.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(7123008)`); err != nil {
				t.Fatal(err)
			}

			cmd := backfillCommand(t, binary, migrationURL, nil)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				done <- cmd.Wait()
				close(done)
			}()
			defer func() {
				_ = cmd.Process.Kill()
				<-done
			}()
			backend := storetest.AwaitLockWaiters(t, st.Pool, holder, 1)[0]
			var query string
			if err := st.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`, int32(backend)).Scan(&query); err != nil ||
				!strings.HasPrefix(strings.TrimSpace(query), "insert into audit_facts_backfill") {
				t.Fatalf("the backend waiting behind the test's lock runs %q, %v; want the held batch's insert", query, err)
			}
			committed := backfilledAt(t, st)
			if len(committed) == 0 || len(committed) >= rows {
				t.Fatalf("%d rows were committed before the held batch; want the first batch's, more than none and fewer than %d", len(committed), rows)
			}

			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			signalled := time.Now()
			var exited error
			select {
			case exited = <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				t.Fatalf("audit-facts backfill was still running five seconds after %s; it wrote %q and %q", sig, stdout.String(), stderr.String())
			}
			run := backfillRun{exit: exitCodeOf(t, exited), stdout: stdout.String(), stderr: stderr.String()}
			t.Logf("audit-facts backfill exited %d %s after %s; stdout %q; stderr %q", run.exit, time.Since(signalled), sig, run.stdout, run.stderr)
			run.failed(t, "the cancelled pass", int64(len(committed)))
			if !strings.Contains(run.stderr, "cancelled") {
				t.Errorf("the cancelled pass said %q; want it to name the cancellation", run.stderr)
			}

			testwait.Until(t, fmt.Sprintf("the held batch's backend %d to end while the test holds its lock", backend), func() (bool, bool) {
				var alive bool
				if err := st.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1)`, int32(backend)).Scan(&alive); err != nil {
					t.Fatal(err)
				}
				return !alive, !alive
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			after := backfilledAt(t, st)
			if len(after) != len(committed) {
				t.Errorf("audit_facts_backfill holds %d rows after the cancelled pass; want the first batch's %d alone", len(after), len(committed))
			}
			keptFrozen(t, "the cancelled pass", committed, after)

			for _, statement := range []string{`drop trigger backfill_insert_waits on audit_facts_backfill`, `drop schema backfill_test cascade`} {
				if _, err := st.Pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			runBackfill(t, backfillCommand(t, binary, migrationURL, nil)).completed(t, "the pass after the cancelled one", int64(rows-len(committed)), active, login)
			finished := backfilledAt(t, st)
			if len(finished) != rows {
				t.Errorf("audit_facts_backfill holds %d rows after the later pass; want all %d", len(finished), rows)
			}
			keptFrozen(t, "the later pass", committed, finished)
		})
	}
}
