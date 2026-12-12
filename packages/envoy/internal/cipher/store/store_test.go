package store

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testServerURL is the URL BROKER_TEST_DATABASE_URL names, skipping t when the variable is unset.
// A test makes its databases on that server (testDatabaseURL, emptySchemaStore, passwordRole) and
// runs its own statements, roles' included, only in those, never in the database it names.
func testServerURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("BROKER_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("BROKER_TEST_DATABASE_URL must be set to run Postgres store tests")
	}
	return url
}

// testDatabaseURL is a new empty database on the BROKER_TEST_DATABASE_URL server
// (testdb.DatabaseOn), dropped when the test ends, skipping t when the variable is unset. Each call
// makes another database, so a test that needs one database in two places calls it once. Every
// migration takes the broker's advisory lock, which Postgres holds for the whole database, so a
// test here migrates in a database of its own rather than in the one the variable names, where the
// migrations of every other test and of every other run on the server would hold it too.
func testDatabaseURL(t *testing.T) string {
	t.Helper()
	return testdb.DatabaseOn(t, testServerURL(t), "", "broker_store_test")
}

// expandedTemplate belongs to this test binary. Empty and versioned migration
// tests keep testDatabaseURL; schema consumers copy this once-migrated database.
var expandedTemplate struct {
	once         sync.Once
	server, name string
	err          error
}

func TestMain(m *testing.M) {
	started := time.Now()
	code := m.Run()
	if expandedTemplate.name != "" {
		ctx, cancel := context.WithDeadline(context.Background(), testdb.TeardownDeadline(started))
		admin, err := pgx.Connect(ctx, expandedTemplate.server)
		if err == nil {
			err = testdb.Drop(ctx, admin, expandedTemplate.name)
			_ = admin.Close(ctx)
		}
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, "drop the store test template:", err)
			code = 1
		}
	}
	os.Exit(code)
}

func expandedDatabaseURL(t *testing.T) string {
	t.Helper()
	server := testServerURL(t)
	expandedTemplate.once.Do(func() {
		expandedTemplate.server = testdb.WithConnectDeadline(t, server)
		expandedTemplate.err = makeExpandedTemplate(testwait.Context(t))
	})
	if expandedTemplate.err != nil {
		t.Fatalf("make the store test template: %v", expandedTemplate.err)
	}
	return testdb.DatabaseOn(t, server, expandedTemplate.name, "broker_store_expanded")
}

func makeExpandedTemplate(ctx context.Context) error {
	server, err := url.Parse(expandedTemplate.server)
	if err != nil {
		return fmt.Errorf("the store test server URL does not parse")
	}
	name, err := testdb.NewDatabaseName("broker_store_template")
	if err != nil {
		return err
	}
	admin, err := pgx.Connect(ctx, expandedTemplate.server)
	if err != nil {
		return err
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" strategy file_copy"); err != nil {
		return err
	}
	expandedTemplate.name = name
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return err
	}
	template, err := Open(ctx, testdb.DatabaseURL(*server, name))
	if err != nil {
		return err
	}
	defer template.Close()
	return template.MigrateAll(ctx)
}

func TestMigrateIsIdempotentAndCreatesTables(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool.Close()
	for range 2 {
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	err = s.Pool.QueryRow(ctx, `select count(*) from information_schema.tables where table_schema='public' and table_name in
		('launcher_credentials','enrollments','requests','request_secrets','grants','proof_jtis','audit',
		 'credential_requests','credential_request_events',
		 'oauth_device_codes','oauth_access_tokens','oauth_refresh_tokens','oauth_dpop_proofs',
		 'oauth_dpop_nonces','oauth_provider_secret')`).Scan(&n)
	if err != nil || n != 15 {
		t.Fatalf("expected 15 tables, got %d (%v)", n, err)
	}
	// Migration 0006: approval by Dispatch login keeps no approver keys, seeds or ceremonies;
	// migration 0017: the machine login's device grant keeps no poll table.
	err = s.Pool.QueryRow(ctx, `select count(*) from information_schema.tables where table_schema='public' and table_name in
		('approver_keys','approver_key_seeds','webauthn_ceremonies','machine_login_polls')`).Scan(&n)
	if err != nil || n != 0 {
		t.Fatalf("expected the approver key and machine-login poll tables dropped, found %d (%v)", n, err)
	}
}

// TestTerminalEventNamesMatchTheDecisionIndex pins record.TerminalEventNames to the predicate of
// credential_request_decision, the partial unique index that holds a record to one terminal
// event, so the Go list and the index cannot drift apart. It compares the whole deparsed
// predicate Postgres reports, built fresh from the Go list, rather than extracting the quoted
// literals out of it: a predicate reshaped around the same literals (`event not in (...)`, or one
// naming an unrelated column such as `actor in (...)`) must fail this test on its own, not only
// the sweeper and lock tests that happen to depend on the real predicate.
func TestTerminalEventNamesMatchTheDecisionIndex(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var definition string
	if err := s.Pool.QueryRow(ctx, `select indexdef from pg_indexes where schemaname='public' and indexname='credential_request_decision'`).
		Scan(&definition); err != nil {
		t.Fatalf("read credential_request_decision: %v", err)
	}
	_, predicate, found := strings.Cut(definition, " WHERE ")
	if !found {
		t.Fatalf("credential_request_decision = %q, want a partial index", definition)
	}
	names := record.TerminalEventNames()
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = fmt.Sprintf("'%s'::text", name)
	}
	want := fmt.Sprintf("(event = ANY (ARRAY[%s]))", strings.Join(quoted, ", "))
	if predicate != want {
		t.Fatalf("credential_request_decision's predicate = %q, want %q (from record.TerminalEventNames() = %v)", predicate, want, names)
	}
}

func TestMigrationFiveShapesTheRecordTables(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// The whole test runs inside one transaction that is always rolled back, never committed, so
	// the fixed record id below can never collide with a leftover row from a prior run against the
	// same long-lived database. Each statement expected to fail runs inside its own savepoint
	// (tx.Begin on a pgx.Tx opens a SAVEPOINT), since a failed statement would otherwise abort the
	// whole outer transaction and every later statement.
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	const recordID = "deadbeef00000000000000000000000000000000000000000000000000000000"
	if _, err := tx.Exec(ctx, `insert into credential_requests (id, body, kind, approver, expires_at)
		values ($1, 'body', 'agent_secret', 'alice', now() + interval '1 hour')`, recordID); err != nil {
		t.Fatalf("insert credential_requests: %v", err)
	}

	func() {
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer sp.Rollback(ctx)
		if _, err := sp.Exec(ctx, `update credential_requests set code='x' where id=$1`, recordID); err == nil {
			t.Fatal("expected update on credential_requests to fail")
		} else if !strings.Contains(err.Error(), "credential requests are append-only") {
			t.Fatalf("expected append-only error, got %v", err)
		}
	}()

	if _, err := tx.Exec(ctx, `insert into credential_request_events (record_id, event, actor) values ($1, 'approved', 'alice')`, recordID); err != nil {
		t.Fatalf("insert first decision event: %v", err)
	}

	func() {
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer sp.Rollback(ctx)
		if _, err := sp.Exec(ctx, `insert into credential_request_events (record_id, event, actor) values ($1, 'denied', 'alice')`, recordID); err == nil {
			t.Fatal("expected second decision event to violate credential_request_decision")
		} else if !strings.Contains(err.Error(), "credential_request_decision") {
			t.Fatalf("expected unique-index violation naming credential_request_decision, got %v", err)
		}
	}()
}

func TestMigrationFiveHandlesPreexistingLauncherCredentialsRow(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool.Close()

	// Migration 0005 adds NOT NULL columns to launcher_credentials, a table migration 0001
	// created, not 0005 itself. Postgres refuses ALTER TABLE ... ADD COLUMN ... NOT NULL with no
	// DEFAULT the instant the table holds even one row - exactly the state every deployed v8
	// launcher credential leaves behind. This applies 0001-0004 by hand inside an isolated
	// schema (dropped on rollback, so it can never collide with the shared long-lived database's
	// own already-migrated public schema), inserts a v8-shaped row against that schema, then
	// runs 0005 and confirms it both succeeds and clears the table - the exact scenario every
	// other test misses, since Migrate always starts from an empty database.
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `create schema migration_five_fix`); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	if _, err := tx.Exec(ctx, `set local search_path to migration_five_fix`); err != nil {
		t.Fatalf("set search_path: %v", err)
	}

	for _, version := range []string{
		"0001_init.up.sql",
		"0002_launcher_request_service.up.sql",
		"0003_enrollment_subject.up.sql",
		"0004_ask_retraction.up.sql",
	} {
		sql, err := migrationFiles.ReadFile("migrations/" + version)
		if err != nil {
			t.Fatalf("read %s: %v", version, err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", version, err)
		}
	}

	if _, err := tx.Exec(ctx, `insert into launcher_credentials (id, host, token_hash) values (gen_random_uuid(), 'launcher.example.com', 'x')`); err != nil {
		t.Fatalf("insert v8-shaped launcher_credentials row: %v", err)
	}

	sql, err := migrationFiles.ReadFile("migrations/0005_credential_requests.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("migration 0005 should succeed against a pre-existing launcher_credentials row: %v", err)
	}

	var n int
	if err := tx.QueryRow(ctx, `select count(*) from launcher_credentials`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("expected migration 0005 to delete the pre-existing row, got %d remaining", n)
	}
}

// TestMigrationSevenKeysLiveEnrollmentsBySlot applies 0001-0006 by hand inside an isolated schema
// (dropped on rollback, as TestMigrationFiveHandlesPreexistingLauncherCredentialsRow does), writes
// a live box and a live pod enrollment the way a broker before slots did, then runs 0007: both
// rows keep their identity with the empty slot, a second slot of the same pod is a live row of its
// own, and a second live row in one slot is still refused, by the new index and not the old one.
func TestMigrationSevenKeysLiveEnrollmentsBySlot(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool.Close()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `create schema migration_seven_slot`); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	if _, err := tx.Exec(ctx, `set local search_path to migration_seven_slot`); err != nil {
		t.Fatalf("set search_path: %v", err)
	}
	apply := func(version string) {
		t.Helper()
		sql, err := migrationFiles.ReadFile("migrations/" + version)
		if err != nil {
			t.Fatalf("read %s: %v", version, err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", version, err)
		}
	}
	for _, version := range []string{
		"0001_init.up.sql",
		"0002_launcher_request_service.up.sql",
		"0003_enrollment_subject.up.sql",
		"0004_ask_retraction.up.sql",
		"0005_credential_requests.up.sql",
		"0006_approval_by_login.up.sql",
	} {
		apply(version)
	}
	const credential = "00000000-0000-0000-0000-0000000000c1"
	if _, err := tx.Exec(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'legion-daemon', 'cluster', 'tp-launcher', '{}'::jsonb, now() + interval '1 day')`, credential); err != nil {
		t.Fatalf("insert launcher credential: %v", err)
	}
	enrol := func(sp pgx.Tx, id, kind, runtimeID, thumbprint string, slot *string) error {
		columns, values, args := "", "", []any{id, kind, runtimeID, thumbprint, credential}
		if slot != nil {
			columns, values, args = ", slot", ", $6", append(args, *slot)
		}
		_, err := sp.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at`+columns+`)
			values ($1, $2, $3, $4, $5, now() + interval '1 hour'`+values+`)`, args...)
		return err
	}
	if err := enrol(tx, "00000000-0000-0000-0000-0000000000e1", "box", "box-1", "tp-box", nil); err != nil {
		t.Fatalf("insert pre-slot box enrollment: %v", err)
	}
	if err := enrol(tx, "00000000-0000-0000-0000-0000000000e2", "pod", "pod-uid-1", "tp-pod", nil); err != nil {
		t.Fatalf("insert pre-slot pod enrollment: %v", err)
	}

	apply("0007_enrollment_slot.up.sql")

	var empty int
	if err := tx.QueryRow(ctx, `select count(*) from enrollments where slot = ''`).Scan(&empty); err != nil || empty != 2 {
		t.Fatalf("pre-slot enrollments with the empty slot = %d (%v), want both", empty, err)
	}
	var indexes []string
	rows, err := tx.Query(ctx, `select indexname from pg_indexes where schemaname = 'migration_seven_slot' and tablename = 'enrollments' order by indexname`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		indexes = append(indexes, name)
	}
	rows.Close()
	if strings.Join(indexes, ",") != "enrollments_live_runtime_slot,enrollments_pkey" {
		t.Fatalf("enrollments indexes = %v, want the slot index and the primary key alone", indexes)
	}

	inSavepoint := func(insert func(sp pgx.Tx) error) error {
		t.Helper()
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer sp.Rollback(ctx)
		if err := insert(sp); err != nil {
			return err
		}
		return sp.Commit(ctx)
	}
	implementer, reviewer := "implementer-g1", "reviewer-g1"
	for id, slot := range map[string]*string{"00000000-0000-0000-0000-0000000000a1": &implementer, "00000000-0000-0000-0000-0000000000a2": &reviewer} {
		if err := inSavepoint(func(sp pgx.Tx) error { return enrol(sp, id, "pod", "pod-uid-1", "tp-"+*slot, slot) }); err != nil {
			t.Fatalf("second live enrollment of pod-uid-1 in slot %s: %v", *slot, err)
		}
	}
	for name, slot := range map[string]*string{"the empty slot": nil, "slot implementer-g1": &implementer} {
		err := inSavepoint(func(sp pgx.Tx) error {
			return enrol(sp, "00000000-0000-0000-0000-0000000000ff", "pod", "pod-uid-1", "tp-other", slot)
		})
		if err == nil || !strings.Contains(err.Error(), "enrollments_live_runtime_slot") {
			t.Fatalf("a second live row of pod-uid-1 in %s = %v, want a violation of enrollments_live_runtime_slot", name, err)
		}
	}
	if _, err := tx.Exec(ctx, `update enrollments set revoked_at = now() where slot = $1`, implementer); err != nil {
		t.Fatal(err)
	}
	if err := inSavepoint(func(sp pgx.Tx) error {
		return enrol(sp, "00000000-0000-0000-0000-0000000000fe", "pod", "pod-uid-1", "tp-implementer-again", &implementer)
	}); err != nil {
		t.Fatalf("re-enrolling a revoked slot: %v", err)
	}
}

// migrationSchema opens a transaction with search_path set to a fresh schema of its own, dropped
// on rollback, and applies to it every embedded migration before version below, as a broker of
// that time left the database; apply then applies one more by its file name.
func migrationSchema(t *testing.T, schema string, below int) (tx pgx.Tx, apply func(file string)) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Pool.Close)
	tx, err = s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if _, err := tx.Exec(ctx, `create schema `+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	if _, err := tx.Exec(ctx, `set local search_path to `+schema); err != nil {
		t.Fatalf("set search_path: %v", err)
	}
	apply = func(file string) {
		t.Helper()
		sql, err := migrationFiles.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.Version < below {
			apply(m.Name)
		}
	}
	return tx, apply
}

// TestMigrationTwelveMakesEveryMachineSessionOneKind writes a live box, host and pod enrollment
// the way a broker before 0012 did, then runs 0012: the box and host rows read as kind session,
// the pod row stays pod, and box and host are refused from then on.
func TestMigrationTwelveMakesEveryMachineSessionOneKind(t *testing.T) {
	ctx := context.Background()
	tx, apply := migrationSchema(t, "migration_twelve_kind", 12)
	const credential = "00000000-0000-0000-0000-0000000000c1"
	if _, err := tx.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'example-host-devbox', 'tp-launcher', '{}'::jsonb, now() + interval '1 day')`, credential); err != nil {
		t.Fatalf("insert launcher credential: %v", err)
	}
	enrol := func(sp pgx.Tx, id, kind string) error {
		_, err := sp.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
			values ($1, $2, $3, $4, $5, now() + interval '1 hour')`, id, kind, kind+"-1", "tp-"+id, credential)
		return err
	}
	rows := map[string]string{
		"00000000-0000-0000-0000-0000000000e1": "box",
		"00000000-0000-0000-0000-0000000000e2": "host",
		"00000000-0000-0000-0000-0000000000e3": "pod",
	}
	for id, kind := range rows {
		if err := enrol(tx, id, kind); err != nil {
			t.Fatalf("insert %s enrollment before 0012: %v", kind, err)
		}
	}

	apply("0012_one_session_kind.up.sql")

	want := map[string]string{
		"00000000-0000-0000-0000-0000000000e1": "session",
		"00000000-0000-0000-0000-0000000000e2": "session",
		"00000000-0000-0000-0000-0000000000e3": "pod",
	}
	for id, kind := range want {
		var got string
		if err := tx.QueryRow(ctx, `select kind from enrollments where id = $1`, id).Scan(&got); err != nil || got != kind {
			t.Fatalf("enrollment %s (was %s) after 0012 = %q (%v), want %q", id, rows[id], got, err, kind)
		}
	}
	for _, kind := range []string{"box", "host"} {
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = enrol(sp, "00000000-0000-0000-0000-0000000000f"+fmt.Sprint(len(kind)), kind)
		_ = sp.Rollback(ctx)
		if err == nil || !strings.Contains(err.Error(), "enrollments_kind_check") {
			t.Fatalf("a %s enrollment after 0012 = %v, want a violation of enrollments_kind_check", kind, err)
		}
	}
	if err := enrol(tx, "00000000-0000-0000-0000-0000000000e4", "session"); err != nil {
		t.Fatalf("a session enrollment after 0012: %v", err)
	}
}

// TestMigrationThirteenLetsAGrantLastUntilItsSessionEnds runs 0013 over a database 0012 left: a
// request may name no lifetime and its grant no expiry, the shape of a grant that lasts until its
// session ends, while a grant written with an expiry keeps it.
func TestMigrationThirteenLetsAGrantLastUntilItsSessionEnds(t *testing.T) {
	ctx := context.Background()
	tx, apply := migrationSchema(t, "migration_thirteen_lifetime", 13)
	const credential, enrollment = "00000000-0000-0000-0000-0000000000c1", "00000000-0000-0000-0000-0000000000e1"
	if _, err := tx.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'example-host-devbox', 'tp-launcher', '{}'::jsonb, now() + interval '1 day')`, credential); err != nil {
		t.Fatalf("insert launcher credential: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'session', 'session-1', 'tp-session', $2, now() + interval '1 hour')`, enrollment, credential); err != nil {
		t.Fatalf("insert enrollment: %v", err)
	}
	insert := func(request string, lifetime *int) error {
		if _, err := tx.Exec(ctx, `insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds)
			values ($1, $2, 'why', 'granted', 'v1', $3)`, request, enrollment, lifetime); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into grants (id, request_id, enrollment_id, expires_at)
			values (gen_random_uuid(), $1, $2, now() + make_interval(secs => $3))`, request, enrollment, lifetime)
		return err
	}
	hour := 3600
	if err := insert("00000000-0000-0000-0000-0000000000a1", &hour); err != nil {
		t.Fatalf("a request with a lifetime before 0013: %v", err)
	}

	apply("0013_grant_until_session_ends.up.sql")

	if err := insert("00000000-0000-0000-0000-0000000000a2", nil); err != nil {
		t.Fatalf("a request with no lifetime and a grant with no expiry after 0013: %v", err)
	}
	var withExpiry, withoutExpiry int
	if err := tx.QueryRow(ctx, `select count(*) filter (where expires_at is not null), count(*) filter (where expires_at is null) from grants`).
		Scan(&withExpiry, &withoutExpiry); err != nil || withExpiry != 1 || withoutExpiry != 1 {
		t.Fatalf("grants after 0013: %d with an expiry, %d without (%v), want one of each", withExpiry, withoutExpiry, err)
	}
}

// TestMigrationTwentyAdmitsAVMEnrollment runs 0020 over a database 0019 left: a vm enrollment is
// refused before it and accepted after it, and enrollments_kind_check, under that name, admits
// exactly session, pod and vm, so box, host and any other kind stay refused.
func TestMigrationTwentyAdmitsAVMEnrollment(t *testing.T) {
	ctx := context.Background()
	tx, apply := migrationSchema(t, "migration_twenty_vm_kind", 20)
	const credential = "00000000-0000-0000-0000-0000000000c1"
	if _, err := tx.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'example-host-devbox', 'tp-launcher', '{}'::jsonb, now() + interval '1 day')`, credential); err != nil {
		t.Fatalf("insert launcher credential: %v", err)
	}
	enrol := func(sp pgx.Tx, id, kind string) error {
		_, err := sp.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
			values ($1, $2, $3, $4, $5, now() + interval '1 hour')`, id, kind, kind+"-1", "tp-"+id, credential)
		return err
	}
	refused := func(when, id, kind string) {
		t.Helper()
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = enrol(sp, id, kind)
		if rollback := sp.Rollback(ctx); rollback != nil {
			t.Fatalf("roll back the %s enrollment's savepoint: %v", kind, rollback)
		}
		if err == nil || !strings.Contains(err.Error(), "enrollments_kind_check") {
			t.Fatalf("a %s enrollment %s = %v, want a violation of enrollments_kind_check", kind, when, err)
		}
	}
	refused("before 0020", "00000000-0000-0000-0000-0000000000e1", "vm")

	apply("0020_vm_enrollment_kind.up.sql")

	const vm = "00000000-0000-0000-0000-0000000000e2"
	if err := enrol(tx, vm, "vm"); err != nil {
		t.Fatalf("a vm enrollment after 0020: %v", err)
	}
	var got string
	if err := tx.QueryRow(ctx, `select kind from enrollments where id = $1`, vm).Scan(&got); err != nil || got != "vm" {
		t.Fatalf("vm enrollment after 0020 = %q (%v), want %q", got, err, "vm")
	}
	for i, kind := range []string{"box", "host", "container"} {
		refused("after 0020", fmt.Sprintf("00000000-0000-0000-0000-0000000000f%d", i), kind)
	}
	var definition string
	if err := tx.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'enrollments'::regclass and conname = 'enrollments_kind_check'`).Scan(&definition); err != nil {
		t.Fatalf("read enrollments_kind_check after 0020: %v", err)
	}
	const want = `CHECK ((kind = ANY (ARRAY['session'::text, 'pod'::text, 'vm'::text])))`
	if definition != want {
		t.Fatalf("enrollments_kind_check after 0020 = %q, want %q", definition, want)
	}
}

// TestTheBuildBeforeTwentyStillReadsAndWritesItsOwnKinds holds 0020 to a rolling deploy, where the
// build before it keeps serving over the migrated database: the session and pod rows that build
// wrote at 0019 survive 0020 unchanged, and the session and pod rows it writes after 0020 are
// stored and read back as at 0019. It writes a vm row after 0020 as well, so the test fails unless
// 0020 widened the check: session and pod alone pass under 0012's constraint, which would let an
// empty 0020 file through.
func TestTheBuildBeforeTwentyStillReadsAndWritesItsOwnKinds(t *testing.T) {
	ctx := context.Background()
	tx, apply := migrationSchema(t, "migration_twenty_previous_build", 20)
	const credential = "00000000-0000-0000-0000-0000000000c1"
	if _, err := tx.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'example-host-devbox', 'tp-launcher', '{}'::jsonb, now() + interval '1 day')`, credential); err != nil {
		t.Fatalf("insert launcher credential: %v", err)
	}
	type enrollment struct{ kind, runtimeID, thumbprint string }
	enrol := func(when, id, kind string) enrollment {
		t.Helper()
		row := enrollment{kind: kind, runtimeID: kind + "-" + id[len(id)-2:], thumbprint: "tp-" + id}
		if _, err := tx.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
			values ($1, $2, $3, $4, $5, now() + interval '1 hour')`, id, row.kind, row.runtimeID, row.thumbprint, credential); err != nil {
			t.Fatalf("insert %s enrollment %s: %v", kind, when, err)
		}
		return row
	}
	rows := map[string]enrollment{
		"00000000-0000-0000-0000-0000000000e1": enrol("before 0020", "00000000-0000-0000-0000-0000000000e1", "session"),
		"00000000-0000-0000-0000-0000000000e2": enrol("before 0020", "00000000-0000-0000-0000-0000000000e2", "pod"),
	}

	apply("0020_vm_enrollment_kind.up.sql")

	rows["00000000-0000-0000-0000-0000000000e3"] = enrol("after 0020", "00000000-0000-0000-0000-0000000000e3", "session")
	rows["00000000-0000-0000-0000-0000000000e4"] = enrol("after 0020", "00000000-0000-0000-0000-0000000000e4", "pod")
	rows["00000000-0000-0000-0000-0000000000e5"] = enrol("after 0020", "00000000-0000-0000-0000-0000000000e5", "vm")
	for id, want := range rows {
		var got enrollment
		if err := tx.QueryRow(ctx, `select kind, runtime_id, thumbprint from enrollments where id = $1`, id).
			Scan(&got.kind, &got.runtimeID, &got.thumbprint); err != nil || got != want {
			t.Fatalf("enrollment %s after 0020 = %+v (%v), want %+v", id, got, err, want)
		}
	}
}

// TestMigrationTwentySixRetiresVMEnrollmentsAndDropsTheKind runs 0026 over a database 0025 left,
// holding a live vm enrollment with a live grant and a pending request under it: the enrollment
// is revoked and reads as a session from then on, the grant is revoked, the request is
// cancelled, each of the three is written with its audit row, and the kind is gone from
// enrollments_kind_check, so no vm row can be written again. The session enrollment beside it is left exactly as it was, which is what says the
// statement selects on the kind and not on the table.
func TestMigrationTwentySixRetiresVMEnrollmentsAndDropsTheKind(t *testing.T) {
	ctx := context.Background()
	tx, apply := migrationSchema(t, "migration_twentysix_vm_kind", 26)
	const credential = "00000000-0000-0000-0000-0000000000c1"
	if _, err := tx.Exec(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, subject, expires_at)
		values ($1, 'example-fleet', 'example-project/example-zone-a/example-vm-1', 'tp-launcher', '{}'::jsonb,
			'example-fleet@example-project.iam.gserviceaccount.com@example-project/example-zone-a/1', now() + interval '1 day')`, credential); err != nil {
		t.Fatalf("insert launcher credential: %v", err)
	}
	enrol := func(id, kind string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
			values ($1, $2, $3, $4, $5, now() + interval '1 hour')`, id, kind, kind+"-1", "tp-"+id, credential); err != nil {
			t.Fatalf("insert %s enrollment: %v", kind, err)
		}
	}
	const vm = "00000000-0000-0000-0000-0000000000e1"
	const session = "00000000-0000-0000-0000-0000000000e2"
	enrol(vm, "vm")
	enrol(session, "session")
	const request = "00000000-0000-0000-0000-00000000001a"
	if _, err := tx.Exec(ctx, `insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds)
		values ($1,$2,'a secret','pending','v1',3600)`, request, vm); err != nil {
		t.Fatalf("insert pending request: %v", err)
	}
	const grant = "00000000-0000-0000-0000-00000000002a"
	if _, err := tx.Exec(ctx, `insert into grants (id, request_id, enrollment_id, expires_at)
		values ($1,$2,$3, now() + interval '1 hour')`, grant, request, vm); err != nil {
		t.Fatalf("insert grant: %v", err)
	}

	apply("0026_drop_vm_enrollment_kind.up.sql")

	var revoked bool
	var kind string
	if err := tx.QueryRow(ctx, `select revoked_at is not null, kind from enrollments where id=$1`, vm).Scan(&revoked, &kind); err != nil || !revoked || kind != "session" {
		t.Fatalf("the vm enrollment after 0026 = revoked %t of kind %q (%v), want it retired and read as a session", revoked, kind, err)
	}
	if err := tx.QueryRow(ctx, `select revoked_at is null from enrollments where id=$1`, session).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("the session enrollment after 0026 = live %t (%v), want it untouched", revoked, err)
	}
	var grantRevoked bool
	var revokedBy *string
	if err := tx.QueryRow(ctx, `select revoked_at is not null, revoked_by from grants where id=$1`, grant).Scan(&grantRevoked, &revokedBy); err != nil ||
		!grantRevoked || revokedBy == nil || *revokedBy != "broker" {
		t.Fatalf("the vm enrollment's grant after 0026 = revoked %t by %v (%v), want it revoked by the broker", grantRevoked, revokedBy, err)
	}
	var state string
	if err := tx.QueryRow(ctx, `select state from requests where id=$1`, request).Scan(&state); err != nil || state != "cancelled" {
		t.Fatalf("the vm enrollment's pending request after 0026 = %q (%v), want cancelled", state, err)
	}
	for _, kind := range []string{"enrollment.revoked", "request.cancelled"} {
		var rows int
		if err := tx.QueryRow(ctx, `select count(*) from audit where kind=$1 and enrollment_id=$2 and actor='broker'`, kind, vm).Scan(&rows); err != nil || rows != 1 {
			t.Errorf("audit rows of kind %s for the retired enrollment = %d (%v), want 1", kind, rows, err)
		}
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = sp.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ('00000000-0000-0000-0000-0000000000e3','vm','vm-2','tp-e3',$1, now() + interval '1 hour')`, credential)
	if rollback := sp.Rollback(ctx); rollback != nil {
		t.Fatalf("roll back the refused vm enrollment's savepoint: %v", rollback)
	}
	if err == nil || !strings.Contains(err.Error(), "enrollments_kind_check") {
		t.Fatalf("a vm enrollment after 0026 = %v, want a violation of enrollments_kind_check", err)
	}
	var definition string
	if err := tx.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'enrollments'::regclass and conname = 'enrollments_kind_check'`).Scan(&definition); err != nil {
		t.Fatalf("read enrollments_kind_check after 0026: %v", err)
	}
	const want = `CHECK ((kind = ANY (ARRAY['session'::text, 'pod'::text])))`
	if definition != want {
		t.Fatalf("enrollments_kind_check after 0026 = %q, want %q", definition, want)
	}
}

// TestMigrationThirtyThreeDismissesWhatTheSweepAlreadyTookOut runs 0033 over a database 0032 left,
// holding one record of each shape the backfill must tell apart, and finds a dismissal by broker
// for exactly the three records the old expiry sweep had already taken out of the approvers'
// lists: a secret request expired, a secret request cancelled after its deadline and a machine
// login with an expired event. A secret request cancelled before its deadline never reached it;
// a pending secret request, overdue or live, and a machine login past its deadline with no event
// are still listed, as they were before 0033; and a decided record has nothing to dismiss. None of
// them gets a row. The table's foreign key, which 0033 adds after the backfill, refuses a
// dismissal of a record the broker does not have.
func TestMigrationThirtyThreeDismissesWhatTheSweepAlreadyTookOut(t *testing.T) {
	ctx := context.Background()
	tx, apply := migrationSchema(t, "migration_thirtythree_dismissals", 33)
	const credential, enrollment = "00000000-0000-0000-0000-0000000000c1", "00000000-0000-0000-0000-0000000000e1"
	if _, err := tx.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'example-host-devbox', 'tp-launcher', '{}'::jsonb, now() + interval '1 day')`, credential); err != nil {
		t.Fatalf("insert launcher credential: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'session', 'session-1', 'tp-session', $2, now() + interval '1 hour')`, enrollment, credential); err != nil {
		t.Fatalf("insert enrollment: %v", err)
	}
	// Each time is minutes from the transaction's now(): deadline is the record's and its request's
	// pending_expires_at, decided the request's decided_at (nil for one still pending), and event
	// the record's terminal event ("" for none).
	event := func(recordID, name string) {
		t.Helper()
		if name == "" {
			return
		}
		if _, err := tx.Exec(ctx, `insert into credential_request_events (record_id, event, actor) values ($1, $2, 'broker')`, recordID, name); err != nil {
			t.Fatalf("insert %s event of %s: %v", name, recordID, err)
		}
	}
	secret := func(recordID, requestID, state string, deadline int, decided *int, terminal string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `insert into credential_requests (id, body, kind, approver, enrollment_id, expires_at)
			values ($1, 'body', 'agent_secret', 'ada@example.com', $2, now() + make_interval(mins => $3))`, recordID, enrollment, deadline); err != nil {
			t.Fatalf("insert record %s: %v", recordID, err)
		}
		if _, err := tx.Exec(ctx, `insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, pending_expires_at, decided_at, record_id)
			values ($1, $2, 'why', $3, 'v1', 3600, now() + make_interval(mins => $4), now() + make_interval(mins => $5), $6)`,
			requestID, enrollment, state, deadline, decided, recordID); err != nil {
			t.Fatalf("insert request of %s: %v", recordID, err)
		}
		event(recordID, terminal)
	}
	login := func(recordID string, deadline int, terminal string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `insert into credential_requests (id, body, kind, approver, code, expires_at)
			values ($1, 'body', 'launcher_credential', 'ada@example.com', $1, now() + make_interval(mins => $2))`, recordID, deadline); err != nil {
			t.Fatalf("insert machine login %s: %v", recordID, err)
		}
		event(recordID, terminal)
	}
	secret("expired-secret", "00000000-0000-0000-0000-0000000000a1", "expired", -120, new(-60), "expired")
	secret("cancelled-after-its-deadline", "00000000-0000-0000-0000-0000000000a2", "cancelled", -120, new(-60), "cancelled")
	secret("cancelled-before-its-deadline", "00000000-0000-0000-0000-0000000000a3", "cancelled", -60, new(-120), "cancelled")
	secret("overdue-pending-secret", "00000000-0000-0000-0000-0000000000a4", "pending", -60, nil, "")
	secret("live-pending-secret", "00000000-0000-0000-0000-0000000000a5", "pending", 60, nil, "")
	secret("granted-secret", "00000000-0000-0000-0000-0000000000a6", "granted", 60, new(-10), "approved")
	login("expired-login", -60, "expired")
	login("overdue-pending-login", -60, "")
	login("denied-login", 60, "denied")

	apply("0033_credential_request_dismissals.up.sql")

	rows, err := tx.Query(ctx, `select record_id from credential_request_dismissals
		where dismissed_by = 'broker' and dismissed_at = now() order by record_id`)
	if err != nil {
		t.Fatalf("read the dismissals: %v", err)
	}
	dismissed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the dismissals: %v", err)
	}
	var total int
	if err := tx.QueryRow(ctx, `select count(*) from credential_request_dismissals`).Scan(&total); err != nil {
		t.Fatalf("count the dismissals: %v", err)
	}
	want := []string{"cancelled-after-its-deadline", "expired-login", "expired-secret"}
	if !slices.Equal(dismissed, want) || total != len(want) {
		t.Fatalf("records 0033 dismissed by broker = %q of %d rows, want exactly %q", dismissed, total, want)
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = sp.Exec(ctx, `insert into credential_request_dismissals (record_id, dismissed_by) values ('no-such-record', 'ada@example.com')`)
	if rollback := sp.Rollback(ctx); rollback != nil {
		t.Fatalf("roll back the refused dismissal's savepoint: %v", rollback)
	}
	if err == nil || !strings.Contains(err.Error(), "credential_request_dismissals_record_id_fkey") {
		t.Fatalf("a dismissal of a record the broker does not have after 0033 = %v, want a violation of credential_request_dismissals_record_id_fkey", err)
	}
}
