package store

import (
	"bytes"
	"context"
	"embed"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These are immutable setup inputs, not an alternative production migration set.
// roles_generate.py exports them only from the pinned commits and checksums.
//
//go:embed testdata/rights_history/*.up.sql
var originalRightsFiles embed.FS

const rightsRepairMigration = "20261211084614_database_rights_repair.up.sql"

// The two published collector layouts are immutable real setup inputs too.
//
//go:embed testdata/rights_history/pre_nested/*.up.sql testdata/rights_history/nested/*.up.sql
var collectorRightsHistoryFiles embed.FS

func TestPublishedCollectorHistoriesRemainNoOpUpgrades(t *testing.T) {
	t.Parallel()
	names := []string{
		"20261206180444_audit_expansion.up.sql",
		"20261206230535_audit_projection_spans.up.sql",
		DatabaseRightsMigration,
		rightsRepairMigration,
	}
	for _, history := range []struct {
		directory string
		checksums []string
	}{
		{"pre_nested", []string{
			"f5f6d9529fd2854c6c5b57689475420108b2814eac2f484ec11b27d247a215f5",
			"382a0d805470114c9dc7352523d1b6d20d22ae59ffd54628216a32f9fd05ca40",
			"6e4a39e6c4ea68cbf3d454f67a72cb5e46ecd226b4d38510f27d2e55a539cf64",
			"de488abe4cf10926aab1ac2e6ab653d66cc85357a95f91a82eb6879c201f8dda",
		}},
		{"nested", []string{
			"6ed8782dae608fad83f7e138791c4ea0cb946a331998509bcb459642b60177fe",
			"e3536c9a2ec01acdc0fc7692733af1a5467a939c3dab2f38cc78d8435fd37d44",
			"74b5f2119ffda652617beed719b5d95df5df49cec7bf1821af82046637a733d8",
			"562da9f05ac27fb3bbf8d24a45e2056435cc90199f4e83d804e901e1400a432e",
		}},
	} {
		t.Run(history.directory, func(t *testing.T) {
			f := preparedFixture(t)
			set := currentMigrationOverlay(t)
			for i, name := range names {
				data, err := collectorRightsHistoryFiles.ReadFile("testdata/rights_history/" + history.directory + "/" + name)
				if err != nil {
					t.Fatal(err)
				}
				if actual := pgmigrate.Checksum(data); actual != history.checksums[i] {
					t.Fatalf("immutable %s/%s checksum %s, want %s", history.directory, name, actual, history.checksums[i])
				}
				set["migrations/"+name] = &fstest.MapFile{Data: data}
			}
			// Only this pinned setup uses the historical runner. Its real SQL and
			// ordinary version recorder, not hand-written rows, establish history.
			historical, err := Open(t.Context(), f.login(t, "migration_login"), migrationStartupRole("cipher_migrate"))
			if err != nil {
				t.Fatal(err)
			}
			defer historical.Close()
			if err := historical.migrateAll(t.Context(), set); err != nil {
				t.Fatal(err)
			}
			var before []byte
			if err := f.admin.QueryRow(t.Context(), `select jsonb_agg(to_jsonb(v) order by version)
				from public.broker_schema_migrations v`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			for i, name := range names {
				var applied string
				if err := f.admin.QueryRow(t.Context(), `select applied_checksum from public.broker_schema_migrations
					where version=split_part($1,'_',1)::bigint`, name).Scan(&applied); err != nil || applied != history.checksums[i] {
					t.Fatalf("%s did not record its actual historical applied text: %s, %v", name, applied, err)
				}
			}
			current, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
			if err != nil {
				t.Fatal(err)
			}
			defer current.Close()
			if err := current.MigrateAll(t.Context()); err != nil {
				t.Fatal(err)
			}
			var after []byte
			if err := f.admin.QueryRow(t.Context(), `select jsonb_agg(to_jsonb(v) order by version)
				from public.broker_schema_migrations v`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("no-op upgrade changed a version, name, checksum, applied checksum or application time, including the repair row")
			}
			if err := CheckDatabaseRights(t.Context(), f.admin, "public"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func migratedRightsFixture(t *testing.T) (preparedRoleFixture, *PreparedMigrations) {
	t.Helper()
	f := preparedFixture(t)
	m, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	return f, m
}

func currentRightsGuard(t *testing.T) *rightsGuard {
	t.Helper()
	policy, err := DatabaseRightsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	return &rightsGuard{policy}
}

func currentMigrationOverlay(t *testing.T) fstest.MapFS {
	t.Helper()
	set := fstest.MapFS{}
	files, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := migrationFiles.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+file.Name()] = &fstest.MapFile{Data: data}
	}
	return set
}

func rightsHistory(t *testing.T, db rightsQuerier) []byte {
	t.Helper()
	var data []byte
	if err := db.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(v) order by version),'[]'::jsonb)
	 from public.broker_schema_migrations v where version<>20261211084614`).Scan(&data); err != nil {
		t.Fatal(err)
	}
	return data
}

// A fixture LOGIN URL carries pool_max_conns, which pgxpool consumes and
// PostgreSQL refuses as a startup parameter of a single connection.
func connectLogin(t *testing.T, f preparedRoleFixture, name string) *pgx.Conn {
	t.Helper()
	config, err := pgxpool.ParseConfig(f.login(t, name))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(t.Context(), config.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestInitialRightsAndOriginalExpansionAreReallyRepaired(t *testing.T) {
	t.Parallel()
	f := preparedFixture(t)
	var database string
	if err := f.admin.QueryRow(t.Context(), `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	// The original initial body required CONNECT-only migration rights. Restore
	// that exact historical prerequisite only while running the pinned setup.
	f.exec(t, "revoke create on database "+pgx.Identifier{database}.Sanitize()+" from cipher_migrate,migration_login")
	legacy, err := Open(t.Context(), f.login(t, "migration_login"), migrationStartupRole("cipher_migrate"))
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	set := numberedMigrations(t)
	initial, err := originalRightsFiles.ReadFile("testdata/rights_history/" + DatabaseRightsMigration)
	if err != nil || pgmigrate.Checksum(initial) != "a874aa41e0556f770d2e2abc71a29d5e9454bf8a79d2813005977d7685c7a62a" {
		t.Fatalf("original initial identity: %v", err)
	}
	set["migrations/"+DatabaseRightsMigration] = &fstest.MapFile{Data: initial}
	if err := legacy.migrateAll(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	files, err := fs.ReadDir(originalRightsFiles, "testdata/rights_history")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := originalRightsFiles.ReadFile("testdata/rights_history/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+file.Name()] = &fstest.MapFile{Data: data}
	}
	if err := legacy.migrateAll(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	serving := connectLogin(t, f, "serving_login")
	defer serving.Close(context.Background())
	_, err = serving.Exec(t.Context(), `select public.audit_source_generation()`)
	requireRightsSQLState(t, err, "42501")
	_, err = serving.Exec(t.Context(), `insert into public.audit(kind,actor,detail) values('grant.used','session:repair-proof','{}')`)
	requireRightsSQLState(t, err, "42501")
	before := rightsHistory(t, f.admin)
	// Prepare only the new canonical database prerequisite. Do not run a grant
	// writer that would repair the deliberately deficient history before the repair migration runs.
	f.exec(t, "grant create on database "+pgx.Identifier{database}.Sanitize()+" to cipher_migrate,migration_login")
	m, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, rightsHistory(t, f.admin)) {
		t.Fatal("repair changed a named original version, name, checksum, applied checksum or application time")
	}
	if _, err := serving.Exec(t.Context(), `select public.audit_source_generation(); insert into public.audit(kind,actor,detail) values('grant.used','session:repair-proof','{}')`); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := serving.QueryRow(t.Context(), `select count(*) from public.audit where actor='session:repair-proof'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("repaired serving audit operation committed %d rows: %v", rows, err)
	}
	if err := CheckDatabaseRights(t.Context(), f.admin, "public"); err != nil {
		t.Fatal(err)
	}
}

func TestRightsReplacementsRecordTheActualAppliedText(t *testing.T) {
	t.Parallel()
	f, m := migratedRightsFixture(t)
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if migration.Name != DatabaseRightsMigration && migration.Name != rightsRepairMigration && len(migration.Replaces) == 0 {
			continue
		}
		var name, checksum, applied string
		if err := f.admin.QueryRow(t.Context(), `select name,checksum,applied_checksum from public.broker_schema_migrations where version=$1`, migration.Version).Scan(&name, &checksum, &applied); err != nil {
			t.Fatal(err)
		}
		identity := migration.RecordedIdentity()
		if name != identity.Name || checksum != identity.Checksum || applied != migration.Checksum {
			t.Fatalf("%s recorded (%s,%s,%s), want preserved identity and actual applied text", migration.Name, name, checksum, applied)
		}
	}
	var beforeAt string
	if err := f.admin.QueryRow(t.Context(), `update public.broker_schema_migrations set name=null,checksum=null,applied_checksum=null
	 where version=20261208034000 returning applied_at::text`).Scan(&beforeAt); err != nil {
		t.Fatal(err)
	}
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	var name, checksum, afterAt string
	var applied *string
	if err := f.admin.QueryRow(t.Context(), `select name,checksum,applied_checksum,applied_at::text from public.broker_schema_migrations where version=20261208034000`).Scan(&name, &checksum, &applied, &afterAt); err != nil {
		t.Fatal(err)
	}
	if name != DatabaseRightsMigration || checksum != "a874aa41e0556f770d2e2abc71a29d5e9454bf8a79d2813005977d7685c7a62a" || applied != nil || beforeAt != afterAt {
		t.Fatal("NULL-name backfill invented applied text or changed the initial identity/application time")
	}
	f.exec(t, `update public.broker_schema_migrations set applied_checksum=repeat('0',64) where version=20261208034000`)
	before := completeRoleCatalogSnapshot(t, f.admin)
	if err := m.MigrateAll(t.Context()); !pgmigrate.IsRefusal(err) {
		t.Fatalf("unknown applied text was not refused: %v", err)
	}
	if !bytes.Equal(before, completeRoleCatalogSnapshot(t, f.admin)) {
		t.Fatal("identity refusal changed catalogs or history")
	}
}

func TestExpansionCreationGrantsCommitBeforeTheFirstIndex(t *testing.T) {
	t.Parallel()
	f := preparedFixture(t)
	var database string
	if err := f.admin.QueryRow(t.Context(), `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	// Start from the previously working pre-expansion schema and old initial rights.
	f.exec(t, "revoke create on database "+pgx.Identifier{database}.Sanitize()+" from cipher_migrate,migration_login")
	legacy, err := Open(t.Context(), f.login(t, "migration_login"), migrationStartupRole("cipher_migrate"))
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	set := numberedMigrations(t)
	initial, err := originalRightsFiles.ReadFile("testdata/rights_history/" + DatabaseRightsMigration)
	if err != nil {
		t.Fatal(err)
	}
	set["migrations/"+DatabaseRightsMigration] = &fstest.MapFile{Data: initial}
	if err := legacy.migrateAll(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "grant create on database "+pgx.Identifier{database}.Sanitize()+" to cipher_migrate,migration_login")
	m, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := m.store.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pending, err := m.store.migrateTransactionalOn(t.Context(), m.store.locking.ForRun(), conn.Conn(), migrations, nil, currentRightsGuard(t))
	releaseMigrationConn(t.Context(), conn)
	if err != nil || pending == nil || !pending.NonTransactional {
		t.Fatalf("creating prefix did not reach its first index window: %v, %v", pending, err)
	}
	serving := connectLogin(t, f, "serving_login")
	defer serving.Close(context.Background())
	if _, err := serving.Exec(t.Context(), `insert into public.audit(kind,actor,detail) values('grant.used','session:index-window','{}')`); err != nil {
		t.Fatalf("compatible audit insert lost default-helper EXECUTE before the index build: %v", err)
	}
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedMigrationsCheckSafetyBeforeIdentityDDLUnderLock(t *testing.T) {
	t.Parallel()
	f := preparedFixture(t)
	// Pre-create an integer version table so EnsureIdentityColumns would ALTER it
	// if the locked current-policy safety check did not run first.
	f.exec(t, `set role cipher_migrate; create table public.broker_schema_migrations(version integer primary key, applied_at timestamptz not null default now()); reset role`)
	m, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	holder, err := f.admin.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := advisory.Xact(t.Context(), holder, advisory.Migrate()); err != nil {
		t.Fatal(err)
	}
	watch, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.MigrateAll(t.Context()) }()
	testwait.Until(t, "the prepared runner after read-only preflight to wait on the migration lock", func() (bool, bool) {
		var waiting bool
		if err := watch.QueryRow(t.Context(), `select exists(select from pg_catalog.pg_locks where locktype='advisory' and not granted and $1=any(pg_catalog.pg_blocking_pids(pid)))`, int32(f.admin.PgConn().PID())).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if _, err := watch.Exec(t.Context(), `set role cipher_migrate; create table public.unlisted_after_preflight(id integer); reset role`); err != nil {
		t.Fatal(err)
	}
	before := completeRoleCatalogSnapshot(t, watch)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "locked current-policy refusal", done); err == nil || !strings.Contains(err.Error(), "unlisted_after_preflight") {
		t.Fatalf("locked safety check: %v", err)
	}
	if !bytes.Equal(before, completeRoleCatalogSnapshot(t, watch)) {
		t.Fatal("locked safety refusal committed identity DDL, ACLs or migration history")
	}
}

func TestPreparedMigrationsValidateThePolicyWithNothingPending(t *testing.T) {
	t.Parallel()
	f, m := migratedRightsFixture(t)
	before := completeRoleCatalogSnapshot(t, f.admin)
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, completeRoleCatalogSnapshot(t, f.admin)) {
		t.Fatal("a safe no-pending migrate changed the catalog")
	}
	for _, defect := range []struct{ name, apply, undo string }{
		{"table", `set role cipher_migrate; create table public.unlisted_current(id integer); reset role`, `drop table public.unlisted_current`},
		{"routine", `set role cipher_migrate; create function public.unlisted_current() returns integer language sql as 'select 1'; reset role`, `drop function public.unlisted_current()`},
		{"type", `set role cipher_migrate; create type public.unlisted_current as enum ('one'); reset role`, `drop type public.unlisted_current`},
		{"operator", `set role cipher_migrate; create operator public.=== (leftarg=integer,rightarg=integer,function=pg_catalog.int4eq); reset role`, `drop operator public.=== (integer,integer)`},
		{"collation", `set role cipher_migrate; create collation public.unlisted_current from pg_catalog."C"; reset role`, `drop collation public.unlisted_current`},
		{"cast", `create cast (public.audit as text) with inout`, `drop cast (public.audit as text)`},
		{"table ACL", `grant all on public.requests to cipher_serving`, `revoke all on public.requests from cipher_serving; grant select,insert,update on public.requests to cipher_serving`},
		{"PUBLIC function ACL", `grant execute on function public.refuse_audit_change() to public`, `revoke execute on function public.refuse_audit_change() from public`},
		{"default ACL", `alter default privileges for role cipher_migrate grant all on tables to cipher_serving`, `alter default privileges for role cipher_migrate revoke all on tables from cipher_serving`},
	} {
		t.Run(defect.name, func(t *testing.T) {
			f.exec(t, defect.apply)
			before := completeRoleCatalogSnapshot(t, f.admin)
			if err := m.MigrateAll(t.Context()); err == nil {
				t.Fatal("no-pending migrate accepted committed policy drift")
			}
			if !bytes.Equal(before, completeRoleCatalogSnapshot(t, f.admin)) {
				t.Fatal("no-pending refusal changed catalogs or history")
			}
			f.exec(t, defect.undo)
		})
	}
}

func TestPreparedMigrationsRejectUnsafeAuditHelpers(t *testing.T) {
	t.Parallel()
	f, m := migratedRightsFixture(t)
	for _, defect := range []struct{ signature, change string }{
		{"audit_at()", "stable"},
		{"audit_at()", "security definer"},
		{"audit_source_generation()", "security invoker"},
		{"audit_source_generation()", "set search_path=public,pg_catalog,pg_temp"},
		{"audit_source_generation()", "strict"},
		{"audit_projection_spans_v1(xid8,text,uuid,uuid,uuid,text,jsonb,jsonb)", "volatile"},
		{"audit_projection_spans_v1(xid8,text,uuid,uuid,uuid,text,jsonb,jsonb)", "security definer"},
	} {
		t.Run(defect.signature+"/"+defect.change, func(t *testing.T) {
			var definition string
			if err := f.admin.QueryRow(t.Context(), `select pg_catalog.pg_get_functiondef($1::regprocedure)`, "public."+defect.signature).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			f.exec(t, "alter function public."+defect.signature+" "+defect.change)
			before := completeRoleCatalogSnapshot(t, f.admin)
			if err := m.MigrateAll(t.Context()); err == nil {
				t.Fatal("unsafe helper definition was accepted")
			}
			if !bytes.Equal(before, completeRoleCatalogSnapshot(t, f.admin)) {
				t.Fatal("helper refusal changed catalogs or history")
			}
			f.exec(t, definition)
		})
	}
	var definition string
	if err := f.admin.QueryRow(t.Context(), `select pg_catalog.pg_get_functiondef('public.audit_source_generation()'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `create or replace function public.audit_source_generation() returns uuid language plpgsql volatile security definer set search_path=pg_catalog,public,pg_temp as $$begin return gen_random_uuid(); end$$`)
	if err := m.MigrateAll(t.Context()); err == nil {
		t.Fatal("the generation definer accepted a different body")
	}
	f.exec(t, definition)
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatalf("exact restored helpers were refused: %v", err)
	}
}

func TestScopedRightsPreserveNamedExtensionTypeACLs(t *testing.T) {
	t.Parallel()
	f := preparedFixture(t)
	f.exec(t, `create extension btree_gist with schema public; grant usage on type public.gbtreekey4 to public`)
	var before string
	if err := f.admin.QueryRow(t.Context(), `select typacl::text from pg_catalog.pg_type where oid='public.gbtreekey4'::regtype`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	m, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	var after string
	if err := f.admin.QueryRow(t.Context(), `select typacl::text from pg_catalog.pg_type where oid='public.gbtreekey4'::regtype`).Scan(&after); err != nil || before != after {
		t.Fatalf("scoped historical snapshots changed the named extension's raw typacl: %q -> %q, %v", before, after, err)
	}
	f.exec(t, `create type public.unlisted_extension_type as enum ('one'); alter extension btree_gist add type public.unlisted_extension_type`)
	snapshot := completeRoleCatalogSnapshot(t, f.admin)
	if err := m.MigrateAll(t.Context()); err == nil || !strings.Contains(err.Error(), "unlisted_extension_type") {
		t.Fatalf("arbitrary extension member was not refused: %v", err)
	}
	if !bytes.Equal(snapshot, completeRoleCatalogSnapshot(t, f.admin)) {
		t.Fatal("unknown extension refusal changed catalogs or history")
	}
}

func TestPreparedMigrationRollsBackAnUnsafePrefixBeforeAnIndex(t *testing.T) {
	t.Parallel()
	f, m := migratedRightsFixture(t)
	set := currentMigrationOverlay(t)
	// These labelled identities are synthetic test inputs, not authoring times.
	set["migrations/20990101000001_fixture_prefix.up.sql"] = &fstest.MapFile{Data: []byte(`alter table public.audit add column fixture_prefix integer`)}
	set["migrations/20990101000002_fixture_unsafe.up.sql"] = &fstest.MapFile{Data: []byte(`create table public.fixture_unlisted(id integer)`)}
	set["migrations/20990101000003_fixture_index.up.sql"] = &fstest.MapFile{Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists fixture_prefix_index on public.audit(id);")}
	before := completeRoleCatalogSnapshot(t, f.admin)
	if err := m.store.migrate(t.Context(), set, currentRightsGuard(t)); err == nil || !strings.Contains(err.Error(), "fixture_unlisted") {
		t.Fatalf("unsafe transactional prefix: %v", err)
	}
	if !bytes.Equal(before, completeRoleCatalogSnapshot(t, f.admin)) {
		t.Fatal("unsafe prefix committed DDL, ACLs or version rows, or started its index")
	}
}

func TestPreparedConcurrentIndexRechecksPolicyBeforeRecording(t *testing.T) {
	t.Parallel()
	f, m := migratedRightsFixture(t)
	set := currentMigrationOverlay(t)
	set["migrations/20990101000001_fixture_window.up.sql"] = &fstest.MapFile{Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists fixture_window_index on public.audit(id);")}
	holder, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	tx, err := holder.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `insert into public.audit(kind,actor,detail) values('grant.used','fixture:index-holder','{}')`); err != nil {
		t.Fatal(err)
	}
	before := rightsHistory(t, f.admin)
	done := make(chan error, 1)
	guard := currentRightsGuard(t)
	go func() { done <- m.store.migrate(t.Context(), set, guard) }()
	testwait.Until(t, "the guarded concurrent-index window", func() (bool, bool) {
		var building bool
		if err := f.admin.QueryRow(t.Context(), `select exists(select from pg_catalog.pg_stat_progress_create_index where datid=(select oid from pg_catalog.pg_database where datname=current_database()))`).Scan(&building); err != nil {
			t.Fatal(err)
		}
		return building, building
	})
	f.exec(t, `set role cipher_migrate; create table public.fixture_window_drift(id integer); reset role`)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the nontransactional record recheck", done); err == nil || !strings.Contains(err.Error(), "fixture_window_drift") {
		t.Fatalf("record recheck did not refuse window drift: %v", err)
	}
	if !bytes.Equal(before, rightsHistory(t, f.admin)) {
		t.Fatal("the rejected index record committed migration history")
	}
	var oid uint32
	var valid bool
	if err := f.admin.QueryRow(t.Context(), `select indexrelid,indisvalid from pg_catalog.pg_index where indexrelid='public.fixture_window_index'::regclass`).Scan(&oid, &valid); err != nil || !valid {
		t.Fatalf("expected rights-neutral valid index residue: %v, %v", valid, err)
	}
	f.exec(t, `drop table public.fixture_window_drift`)
	if err := m.store.migrate(t.Context(), set, guard); err != nil {
		t.Fatal(err)
	}
	var retained uint32
	if err := f.admin.QueryRow(t.Context(), `select 'public.fixture_window_index'::regclass::oid`).Scan(&retained); err != nil || retained != oid {
		t.Fatalf("safe retry replaced its valid index residue: %d -> %d, %v", oid, retained, err)
	}
}

func TestFinalPolicyFailureLeavesOnlyTheConcurrentIndexUnrecorded(t *testing.T) {
	t.Parallel()
	f, m := migratedRightsFixture(t)
	var definition string
	if err := f.admin.QueryRow(t.Context(), `select pg_catalog.pg_get_functiondef('public.audit_at()'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `drop function public.audit_at() cascade`)
	before := rightsHistory(t, f.admin)
	set := currentMigrationOverlay(t)
	set["migrations/20990101000001_fixture_terminal.up.sql"] = &fstest.MapFile{Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists fixture_terminal_index on public.audit(id);")}
	guard := currentRightsGuard(t)
	if err := m.store.migrate(t.Context(), set, guard); err == nil || !strings.Contains(err.Error(), "audit_at") {
		t.Fatalf("terminal expected-set failure was skipped: %v", err)
	}
	if !bytes.Equal(before, rightsHistory(t, f.admin)) {
		t.Fatal("failed terminal validation committed the last index's version record")
	}
	var valid bool
	if err := f.admin.QueryRow(t.Context(), `select indisvalid from pg_catalog.pg_index where indexrelid='public.fixture_terminal_index'::regclass`).Scan(&valid); err != nil || !valid {
		t.Fatalf("missing allowed rights-neutral index residue: %v, %v", valid, err)
	}
	repair, err := RenderDatabaseRightsMigrationFor("audit_at")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, "set role cipher_migrate; "+definition+"; alter table public.audit alter column at set default public.audit_at(); "+string(repair)+" reset role")
	if err := m.store.migrate(t.Context(), set, guard); err != nil {
		t.Fatalf("safe retry after restoring the expected helper: %v", err)
	}
}

func TestDeploymentMetadataAndAdvancedMarkRefusal(t *testing.T) {
	t.Parallel()
	f, m := migratedRightsFixture(t)
	t.Run("advanced mark database refuses with no committed changes", func(t *testing.T) {
		f.exec(t, `set role cipher_migrate; create table public.audit_marks(id integer primary key); reset role`)
		defer f.exec(t, `drop table if exists public.audit_marks`)
		before := completeRoleCatalogSnapshot(t, f.admin)
		if err := m.MigrateAll(t.Context()); err == nil || !strings.Contains(err.Error(), "audit_marks") {
			t.Fatalf("advanced-mark refusal=%v, want unlisted audit_marks refusal", err)
		}
		if !bytes.Equal(before, completeRoleCatalogSnapshot(t, f.admin)) {
			t.Fatal("advanced-mark refusal changed catalogs, ACLs or history")
		}
	})
	t.Run("optional deployment metadata validates exact presence and read-only grants", func(t *testing.T) {
		f.exec(t, `create role broker nologin; create role cipher_drill_observer nologin;
			create schema database_switch authorization cipher_migrate;
			revoke all on schema database_switch from public;
			grant usage on schema database_switch to broker;
			set role cipher_migrate;
			create table database_switch.record(id integer primary key);
			revoke all on table database_switch.record from public;
			revoke all on type database_switch.record from public;
			grant select on table database_switch.record to broker;
			create view public.cipher_drill_audit_ids as select source_generation, id, xact_id from public.audit;
			create view public.cipher_drill_source_state as select active as active_generation from public.audit_generation_registry;
			revoke all on public.cipher_drill_audit_ids, public.cipher_drill_source_state from public, cipher_serving;
			revoke all on type public.cipher_drill_audit_ids, public.cipher_drill_source_state from public, cipher_serving;
			grant select on public.cipher_drill_audit_ids, public.cipher_drill_source_state to cipher_drill_observer;
			reset role;
			grant usage on schema public to cipher_drill_observer`)
		if err := m.MigrateAll(t.Context()); err != nil {
			t.Fatalf("valid deployment metadata was refused: %v", err)
		}
		f.exec(t, `grant insert on table database_switch.record to broker`)
		if err := m.MigrateAll(t.Context()); err == nil || !strings.Contains(err.Error(), "database_switch.record") {
			t.Fatalf("excess metadata write grant was accepted: %v", err)
		}
		f.exec(t, `revoke insert on table database_switch.record from broker; drop view public.cipher_drill_source_state`)
		if err := m.MigrateAll(t.Context()); err == nil || !strings.Contains(err.Error(), "incomplete deployment metadata") {
			t.Fatalf("partial observer projection group was accepted: %v", err)
		}
	})
}
