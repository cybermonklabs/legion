package store

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// emptyDatabase is what emptyStore made a store on: its name, server URL, admin pool and the
// fingerprint of its non-system catalog before the test could write anything.
type emptyDatabase struct {
	name    string
	base    url.URL
	admin   *pgxpool.Pool
	catalog string
}

// emptyStores are the stores emptyStore made that migrateThrough has not been called on, each with
// its emptyDatabase (*Store to emptyDatabase). migrateThrough's first call on one takes it out
// (cloneSource), so a second call on the same store applies migrations, whatever its database
// holds by then.
var emptyStores sync.Map

// migratedTemplates are the databases this test binary migrated through one version each, by
// version: migrateThrough clones one where each migration test used to apply migrations 1 to N to
// its own empty database, the same work in every test. Each template is built once, as a file copy
// of the nearest template below it moved forward by the migrations between (migratedTemplate).
// Descending requests can apply the same migration while building more than one template.
// made records every template created, failed builds included, for TestMain to drop (dropMigratedTemplates).
var migratedTemplates = struct {
	sync.Mutex
	byVersion map[int]string
	made      []string
}{byVersion: map[int]string{}}

// holdsARelation answers whether a database holds a relation of its own: a table, a view, a
// sequence, an index or any other pg_class row outside the server's schemas (pg_catalog,
// information_schema and the toast schemas). A temporary table counts, in its pg_temp schema. A
// database emptyStore made from template1 holds none: the server's template1 holds no relation of
// a schema of its own, and pgvector, which the pod's server keeps in template1, adds types and
// functions alone.
const holdsARelation = `select exists (select from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%')`

// nonSystemCatalog fingerprints the catalogs a test can change without creating a relation.
// Whole rows retain definitions and settings as well as object identities. System schemas are
// excluded, but temporary schemas count. Extensions inherited from template1 are part of the
// baseline, not evidence that the test wrote anything.
const nonSystemCatalog = `select md5(coalesce(string_agg(kind || ':' || entry, E'\n' order by kind, entry), ''))
	from (
		select 'namespace' as kind, row_to_json(n)::text as entry from pg_catalog.pg_namespace n
			where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%'
		union all
		select 'proc', row_to_json(p)::text from pg_catalog.pg_proc p
			join pg_catalog.pg_namespace n on n.oid = p.pronamespace
			where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%'
		union all
		select 'type', row_to_json(t)::text from pg_catalog.pg_type t
			join pg_catalog.pg_namespace n on n.oid = t.typnamespace
			where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%'
		union all
		select 'extension', row_to_json(e)::text from pg_catalog.pg_extension e
		union all
		select 'event_trigger', row_to_json(e)::text from pg_catalog.pg_event_trigger e
		union all
		select 'largeobject_metadata', row_to_json(l)::text from pg_catalog.pg_largeobject_metadata l
		union all
		select 'db_role_setting', row_to_json(s)::text from pg_catalog.pg_db_role_setting s
			where s.setdatabase = (select oid from pg_catalog.pg_database where datname = current_database())
	) objects`

// cloneSource is the template migrateThrough clones for store through version, which it builds
// when this binary has none (migratedTemplate), and the empty database the clone replaces. It is
// "" where the call applies migrations instead: on a store emptyStore did not make, at a second
// call on one, where the database holds a relation (holdsARelation) or its non-system catalog
// changed, and through a version below every migration, where there is nothing to apply.
func cloneSource(t *testing.T, store *Store, all []migrations.Migration, version int) (string, emptyDatabase) {
	t.Helper()
	held, made := emptyStores.LoadAndDelete(store)
	if !made {
		return "", emptyDatabase{}
	}
	empty := held.(emptyDatabase)
	through := versionThrough(all, version)
	if through == 0 {
		return "", empty
	}
	var holds bool
	var catalog string
	if err := store.pool.QueryRow(context.Background(), "select ("+holdsARelation+"), ("+nonSystemCatalog+")").Scan(&holds, &catalog); err != nil {
		t.Fatalf("read whether %s still holds only emptyStore's catalog: %v", empty.name, err)
	}
	if holds || catalog != empty.catalog {
		return "", empty
	}
	return migratedTemplate(t, empty, all, through), empty
}

// versionThrough is the highest version of all at or below version, 0 where there is none: the
// template through version and through versionThrough are one, so migrateThrough(t, store, v-1)
// for a migration v shares the template of the migration below v.
func versionThrough(all []migrations.Migration, version int) int {
	through := 0
	for _, migration := range all {
		if migration.Version > version {
			break
		}
		through = migration.Version
	}
	return through
}

// migratedTemplate is the name of the template migrated through version, a version of all, which
// it builds when this binary has none yet: a file copy of the nearest template below it (of
// template1 where there is none) with JIT off, moved forward by the migrations between, each
// through the store's apply, and then closed to connections. It holds migratedTemplates' lock while
// it builds, so two tests never build one twice and each build starts from every template built
// before it. The build runs on empty's admin pool and is timed as a create span of t's, from its
// create until it is closed to connections, and its migrations as a migrate span inside it; each
// migration apply reports is a store run of its own.
func migratedTemplate(t *testing.T, empty emptyDatabase, all []migrations.Migration, version int) string {
	t.Helper()
	migratedTemplates.Lock()
	defer migratedTemplates.Unlock()
	if name, ok := migratedTemplates.byVersion[version]; ok {
		return name
	}
	base, baseVersion := "", 0
	for built, name := range migratedTemplates.byVersion {
		if built < version && built > baseVersion {
			base, baseVersion = name, built
		}
	}
	ctx := context.Background()
	name := "legion_store_template_" + randomSuffix(t)
	from, source := "", "empty"
	if base != "" {
		from, source = " template "+base, "template"
	}
	create := testdbcost.Start(t, "create", "store.migratedTemplate", testdbcost.String("database", "template"),
		testdbcost.String("from", source), testdbcost.DB(name))
	if err := create.Statement(func() error {
		_, err := empty.admin.Exec(ctx, "create database "+name+from+" strategy file_copy")
		return err
	}); err != nil {
		create.End(err)
		t.Fatalf("create the template %s: %v", name, err)
	}
	migratedTemplates.made = append(migratedTemplates.made, name)
	if _, err := empty.admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		create.End(err)
		t.Fatalf("turn JIT off on the template %s: %v", name, err)
	}
	templateURL := empty.base
	templateURL.Path = "/" + name
	template, err := Open(ctx, templateURL.String())
	if err != nil {
		create.End(err)
		t.Fatalf("open the template %s: %v", name, err)
	}
	// A migration that fails ends the test here; the deferred close still lets the pool go, so a
	// failed build leaves no connection behind for the tests after it. Close may run twice.
	defer template.Close()
	migrate := testdbcost.Start(t, "migrate", "store.migratedTemplate", testdbcost.DB(name))
	err = applyMigrationsAbove(ctx, template, all, baseVersion, version)
	migrate.End(err)
	if err != nil {
		create.End(err)
		t.Fatalf("migrate the template %s through %d: %v", name, version, err)
	}
	// Postgres copies no database a session is connected to, so the template is left with none,
	// and refuses connections from here on, so a stray one cannot make a copy fail.
	template.Close()
	if _, err := empty.admin.Exec(ctx, "alter database "+name+" with allow_connections false"); err != nil {
		create.End(err)
		t.Fatalf("close the template %s to connections: %v", name, err)
	}
	create.End(nil)
	migratedTemplates.byVersion[version] = name
	return name
}

// applyMigrationsAbove applies, in order, the migrations of all numbered above after and up to
// through, each through the store's apply, on a database that records every migration up to after:
// the ones up to after are not judged again.
func applyMigrationsAbove(ctx context.Context, store *Store, all []migrations.Migration, after, through int) error {
	for _, migration := range all {
		if migration.Version <= after {
			continue
		}
		if migration.Version > through {
			break
		}
		if _, err := store.apply(ctx, migration); err != nil {
			return fmt.Errorf("apply %s: %w", migration.Name, err)
		}
	}
	return nil
}

// cloneInto replaces the database empty names, which store is open on and which holds nothing,
// with a file copy of template under the same name, with JIT off, so the store and every cleanup
// emptyStore registered (its drop, the store's close) hold for the copy as they held for the empty
// database. The pool's idle connections are on the database the drop removes: Reset takes them out
// of the pool before the drop, so the next acquire dials the copy, on the pool the test already
// holds. emptyStore's Open leaves no connection in use, and a backend whose close has not reached
// the server yet is ended by the forced drop. The drop is testdb.Drop's span, of no test's, and the
// create and the turn of JIT off are one create span of t's, both of the database's name.
func cloneInto(t *testing.T, store *Store, empty emptyDatabase, template string) error {
	t.Helper()
	store.pool.Reset()
	dropContext, cancel := testwait.TeardownContext(t)
	defer cancel()
	if err := testdb.Drop(dropContext, empty.admin, empty.name); err != nil {
		return fmt.Errorf("drop the empty database: %w", err)
	}
	ctx := context.Background()
	create := testdbcost.Start(t, "create", "daemon.store.migrateThrough", testdbcost.String("database", "test"),
		testdbcost.String("from", "template"), testdbcost.DB(empty.name))
	if err := create.Statement(func() error {
		_, err := empty.admin.Exec(ctx, "create database "+empty.name+" template "+template+" strategy file_copy")
		return err
	}); err != nil {
		create.End(err)
		return fmt.Errorf("create it from %s: %w", template, err)
	}
	_, err := empty.admin.Exec(ctx, testdb.WithoutJIT(empty.name))
	create.End(err)
	if err != nil {
		return fmt.Errorf("turn JIT off on it: %w", err)
	}
	return nil
}

// dropMigratedTemplates drops every template migratedTemplate created after the run, using the
// same bounded retry of SQLSTATE 55006 as a test database's cleanup. A failed drop fails an
// otherwise passing run.
func dropMigratedTemplates(code int) int {
	migratedTemplates.Lock()
	made := migratedTemplates.made
	migratedTemplates.Unlock()
	if len(made) == 0 {
		return code
	}
	failed := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "TestMain: "+format+"\n", args...)
		if code == 0 {
			code = 1
		}
	}
	admin, err := testdb.DatabaseURL(os.Getenv("LEGION_TEST_PG_DSN"), "postgres")
	if err != nil {
		failed("drop the %d template databases migrateThrough made: %v", len(made), err)
		return code
	}
	ctx, cancel := context.WithDeadline(context.Background(), testwait.TeardownDeadline())
	defer cancel()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		failed("connect to the admin database to drop the %d template databases migrateThrough made: %v", len(made), err)
		return code
	}
	defer conn.Close(ctx)
	for _, name := range made {
		if err := dropMigratedTemplate(ctx, conn, name); err != nil {
			failed("drop the template database %s: %v", name, err)
		}
	}
	return code
}

// dropMigratedTemplate keeps the template's own span key and classification while using the
// common retry, including the Statement record for each physical drop attempt.
func dropMigratedTemplate(ctx context.Context, admin testdb.Execer, name string) error {
	return testdb.DropTemplate(ctx, admin, name, "store.TestMain")
}

// busyTemplateDrop refuses the first forced drop as PostgreSQL does while a terminated backend
// is still exiting, then lets the same teardown drop finish.
type busyTemplateDrop struct {
	attempts int
}

func (d *busyTemplateDrop) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	d.attempts++
	if d.attempts == 1 {
		return pgconn.CommandTag{}, &pgconn.PgError{Code: "55006", Message: "a terminated backend has not exited"}
	}
	return pgconn.CommandTag{}, nil
}

func (*busyTemplateDrop) QueryRow(context.Context, string, ...any) pgx.Row {
	return templateDropBackends{}
}

type templateDropBackends struct{}

func (templateDropBackends) Scan(dest ...any) error {
	*dest[0].(*string) = "none"
	return nil
}

func TestDroppingAMigratedTemplateRetriesABackendThatIsStillExiting(t *testing.T) {
	// Not parallel: fake database work must not enter the process's real cost record.
	t.Setenv("DATABASE_COST_DIR", "")
	t.Setenv("RUNNER_TEMP", "")
	admin := &busyTemplateDrop{}
	ctx, cancel := testwait.TeardownContext(t)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- dropMigratedTemplate(ctx, admin, "legion_store_template_retry") }()
	if err := testwait.Receive(t, "the template drop to retry SQLSTATE 55006 and finish", result); err != nil {
		t.Fatal(err)
	}
	if admin.attempts != 2 {
		t.Fatalf("the template teardown made %d attempts, want the refused drop then the successful retry", admin.attempts)
	}
}

// catalogOf is the schema of store's database and the rows its migrations wrote, each as one line,
// sorted: what schemaShape reads (each column with its type, nullability and default, each
// constraint, each function, each index and each version recorded), each relation with its kind,
// each trigger with its definition, and each row of each table but schema_version, whose applied_at
// is the moment its migration ran.
func catalogOf(t *testing.T, store *Store) []string {
	t.Helper()
	catalog := schemaShape(t, store)
	for _, query := range []string{
		`select 'relation ' || relname::text || ' ' || relkind::text from pg_class where relnamespace = current_schema()::regnamespace`,
		`select 'trigger ' || tgrelid::regclass::text || '.' || tgname || ' ' || pg_get_triggerdef(oid) from pg_trigger
			where not tgisinternal and tgrelid in (select oid from pg_class where relnamespace = current_schema()::regnamespace)`,
	} {
		catalog = append(catalog, rowsAsText(t, store, query)...)
	}
	tables := rowsAsText(t, store, `select relname::text from pg_class where relnamespace = current_schema()::regnamespace
		and relkind in ('r', 'p') and relname <> 'schema_version'`)
	for _, table := range tables {
		catalog = append(catalog, rowsAsText(t, store, `select $1::text || ' ' || row_of::text from `+pgx.Identifier{table}.Sanitize()+` row_of`,
			"row "+table)...)
	}
	slices.Sort(catalog)
	return catalog
}

// databaseOID is the oid of store's database, which a database made again under the same name
// does not keep.
func databaseOID(t *testing.T, store *Store) string {
	t.Helper()
	return rowsAsText(t, store, `select oid::text from pg_database where datname = current_database()`)[0]
}

// migrateThrough on a store emptyStore made gives the database migrations 1 to N give: for the
// first version, a middle one, the one whose migration rewrites the outbox's kinds as rows of
// outbox_kinds (the one migration whose rows an empty database keeps), and the newest, the store
// emptyStore and migrateThrough make is a new database (a clone), whose versions recorded, catalog
// (tables, columns with their types and defaults, indexes, constraints, triggers, functions) and
// rows equal those of a database of its own on which each migration up to N was applied one by one
// through the store's apply. A clone keeps its template's applied_at, which is not the moment of a
// fresh run's (0001_init.up.sql's default now(), store.go's apply): each is at or before the moment
// migrateThrough returned, as a fresh run's are.
//
// Control: have cloneSource clone the template one version below N, and each version fails: the
// first's clone holds no schema_version at all, and each other's lacks N.
func TestMigrateThroughAnEmptyStoreGivesTheSchemaItsMigrationsGive(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, row := range []struct {
		name    string
		version int
	}{
		{name: "the first", version: all[0].Version},
		{name: "a middle one", version: all[len(all)/2].Version},
		{name: "the one whose migration rewrites the outbox's kinds as rows", version: migrations.OutboxKinds},
		{name: "the newest", version: all[len(all)-1].Version},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			cloned := emptyStore(t)
			emptyOID := databaseOID(t, cloned)
			migrateThrough(t, cloned, row.version)
			returned := time.Now()
			if databaseOID(t, cloned) == emptyOID {
				t.Fatalf("migrateThrough(%d) on an empty store kept its database: it cloned no template, and this test holds the clone", row.version)
			}
			fresh := emptyStore(t)
			if err := applyMigrationsAbove(ctx, fresh, all, 0, row.version); err != nil {
				t.Fatalf("apply the migrations through %d one by one: %v", row.version, err)
			}
			const versions = `select version::text from schema_version order by schema_version.version`
			if got, want := rowsAsText(t, cloned, versions), rowsAsText(t, fresh, versions); !slices.Equal(got, want) {
				extra, missing := shapeDiff(got, want)
				t.Fatalf("migrateThrough(%d) records versions the migrations applied one by one do not: %v, and lacks versions they record: %v", row.version, extra, missing)
			}
			if got, want := catalogOf(t, cloned), catalogOf(t, fresh); !slices.Equal(got, want) {
				extra, missing := shapeDiff(got, want)
				t.Fatalf("migrateThrough(%d) is not the database of the migrations applied one by one:\nit holds besides: %q\nit lacks: %q", row.version, extra, missing)
			}
			if later := rowsAsText(t, cloned, `select version::text from schema_version where applied_at > $1 order by version`, returned); len(later) != 0 {
				t.Errorf("migrateThrough(%d) records the versions %v applied after it returned at %s", row.version, later, returned)
			}
		})
	}
}

// migrateThrough preserves each kind of object a test can make before it, independently: a
// relation must not mask the function-only, type-only, schema-only or extension-only cases.
func TestMigrateThroughKeepsWhatATestWroteBeforeIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, setup, read, want string
	}{
		{"table", `create table written_before_migrate_through (note text not null);
			insert into written_before_migrate_through values ('kept')`,
			`select note from written_before_migrate_through`, "kept"},
		{"function", `create function written_before_migrate_through() returns text language sql as $$select 'kept'::text$$`,
			`select written_before_migrate_through()`, "kept"},
		{"type", `create type written_before_migrate_through as enum ('kept')`,
			`select 'kept'::written_before_migrate_through::text`, "kept"},
		{"schema", `create schema written_before_migrate_through`,
			`select nspname::text from pg_namespace where nspname = 'written_before_migrate_through'`, "written_before_migrate_through"},
		{"extension", `drop extension if exists pg_trgm; create extension pg_trgm`,
			`select extname::text from pg_extension where extname = 'pg_trgm'`, "pg_trgm"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := emptyStore(t)
			execAll(t, store, row.setup)
			before := databaseOID(t, store)
			migrateThrough(t, store, 10)
			var got string
			if err := store.Pool().QueryRow(ctx, row.read).Scan(&got); err != nil || got != row.want {
				t.Fatalf("after migrateThrough the %s reads %q, %v; want %q", row.name, got, err, row.want)
			}
			if after := databaseOID(t, store); after != before {
				t.Errorf("migrateThrough replaced the database holding the test's %s: oid %s became %s", row.name, before, after)
			}
			if version, err := store.SchemaVersion(ctx); err != nil || version != 10 {
				t.Fatalf("after migrateThrough(10) the schema version = %d, %v; want 10", version, err)
			}
		})
	}
}

// TestTheRollForwardReadsNoEntryARollbackPastTheEntriesNumberedAgain's scenario on a store that
// emptyStore and migrateThrough through the newest version make, a clone of a template, which
// keeps the template's applied_at for each version: the roll forward's
// 20261117064152_step_starts_roll_forward.up.sql reads the applied_at of 20261111225552 against the
// rollback's taken_at, and keeps its verdict.
//
// Control: invert that comparison (v.applied_at < r.taken_at) in a copy of the migration, and the
// roll forward reads the entries numbered again: LEGION-361 step 3, which the earlier release did
// not move, is ended as uncounted.
func TestTheRollForwardReadsNoEntryARollbackPastTheEntriesOnAClonedTemplate(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	_, latest := latestMigration(t)
	migrateThrough(t, store, latest)
	s := rollBackStore{t: t, store: store}
	s.issue("LEGION-361", "LEGION-361", "testing", "", 1)
	s.entry("LEGION-361", "tester")
	s.entry("LEGION-361", "tester")
	s.row("LEGION-361", "step", 3, "open")
	s.issue("LEGION-362", "LEGION-362", "accepting", "", 1)
	s.entry("LEGION-362", "reviewer")
	s.entry("LEGION-362", "reviewer")
	s.row("LEGION-362", "step", 4, "ended")
	s.wayBack()
	s.exec(`update issues set phase = 'retro' where key = 'LEGION-362'`)
	s.exec(`update phases set entry = 1 where entry > 0`)
	s.exec(`update schema_version set applied_at = now() + interval '1 minute' where version = 20261111225552`)
	s.rollForward()
	starts, ends := s.starts(), s.ends()
	if got := starts["LEGION-361 step 3"]; got.run != "open" || len(ends["LEGION-361"]) != 0 {
		t.Errorf("after the roll forward LEGION-361 step 3 = %+v with ends %+v, want its run open: the earlier release did not move it", got, ends["LEGION-361"])
	}
	if got := starts["LEGION-362 step 4"]; got.run != "uncounted" {
		t.Errorf("after the roll forward LEGION-362 step 4 = %+v, want uncounted: no entry says the earlier release ran no review", got)
	}
}
