package store

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"io/fs"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

//go:embed testdata/legion-v34.1.0-migrations.zip
var hotfixMigrationArchive []byte

func TestHotfixStoreBootsOnMain(t *testing.T) {
	t.Parallel()
	hotfixDSN := emptyDatabase(t)
	migrateHotfixStore(t, hotfixDSN)
	upgraded := bootCandidateStore(t, hotfixDSN, "the v34.1.0 hotfix store")

	t.Run("boot", func(t *testing.T) {
		assertMigrationRecords(t, upgraded, "after candidate boot", 1, 20261224064840, 20261224171038)
	})

	t.Run("schema", func(t *testing.T) {
		fresh := bootCandidateStore(t, emptyDatabase(t), "an empty store")
		want := hotfixBootSchema(t, fresh)
		t.Run("hotfix", func(t *testing.T) {
			assertBootSchema(t, upgraded, want)
		})
		t.Run("early_serial", func(t *testing.T) {
			const serial = 20261224064840
			deferred := []int{
				20261223023410,
				20261223063823,
				20261223090502,
				20261223101322,
				20261223101324,
				20261223125516,
				20261223231252,
				20261224023049,
				20261224031636,
				20261224031758,
				20261224034600,
				20261224053600,
				20261224055525,
				20261224171038,
			}
			dsn := earlySerialDatabase(t, serial, deferred)
			early := bootCandidateStore(t, dsn, "the store that recorded the serial migration early")
			assertMigrationRecords(t, early, "after candidate boot", 1, serial)
			assertMigrationRecords(t, early, "after candidate boot", 1, deferred...)
			assertBootSchema(t, early, want)
		})
	})
}

func migrateHotfixStore(t *testing.T, dsn string) {
	t.Helper()
	ctx := testwait.Context(t)
	archive, err := zip.NewReader(bytes.NewReader(hotfixMigrationArchive), int64(len(hotfixMigrationArchive)))
	if err != nil {
		t.Fatalf("open v34.1.0 migration archive: %v", err)
	}
	files, err := fs.Sub(archive, "packages/daemon/internal/store/migrations")
	if err != nil {
		t.Fatalf("open v34.1.0 migrations directory: %v", err)
	}
	all, err := migrations.Load(files)
	if err != nil || len(all) != 373 {
		t.Fatalf("load v34.1.0 SQL: got %d migrations, want 373, error %v", len(all), err)
	}
	store, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database for v34.1.0: %v", err)
	}
	defer store.Close()
	if got, err := store.migrate(ctx, all); err != nil || got != len(all) {
		t.Fatalf("apply v34.1.0 migrations: applied %d of %d, error %v", got, len(all), err)
	}
	assertMigrationRecords(t, store, "after the hotfix replay", 1, 20261224064840, 20261224171038)
}

func earlySerialDatabase(t *testing.T, serial int, deferred []int) string {
	t.Helper()
	dsn := emptyDatabase(t)
	ctx := testwait.Context(t)
	store, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database for early serial replay: %v", err)
	}
	defer store.Close()
	migrateThrough(t, store, deferred[0]-1)
	applyVersion(t, store, serial)
	assertMigrationRecords(t, store, "before candidate boot", 1, serial)
	assertMigrationRecords(t, store, "before candidate boot", 0, deferred...)
	return dsn
}

func assertMigrationRecords(t *testing.T, store *Store, stage string, want int, versions ...int) {
	t.Helper()
	for _, version := range versions {
		if got := timesRecorded(t, store, version); got != want {
			t.Fatalf("%s, migration %d is recorded %d times, want %d", stage, version, got, want)
		}
	}
}

func bootCandidateStore(t *testing.T, dsn, startingState string) *Store {
	t.Helper()
	ctx := testwait.Context(t)
	store, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("candidate open on %s: %v", startingState, err)
	}
	t.Cleanup(store.Close)
	applied, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("candidate migration on %s after applying %d migrations: %v", startingState, applied, err)
	}
	t.Logf("candidate opened %s and applied %d migrations", startingState, applied)
	return store
}

func assertBootSchema(t *testing.T, upgraded *Store, want []string) {
	t.Helper()
	got := hotfixBootSchema(t, upgraded)
	if extra, missing := shapeDiff(got, want); len(extra)+len(missing) != 0 {
		t.Fatalf("logical schema differs after candidate boot\nonly on upgraded store:\n%s\nonly on fresh store:\n%s",
			strings.Join(extra, "\n"), strings.Join(missing, "\n"))
	}
}

func hotfixBootSchema(t *testing.T, store *Store) []string {
	t.Helper()
	const query = `with namespaces as (
		select oid, nspname from pg_namespace
		where nspname not in ('pg_catalog', 'information_schema')
			and nspname not like 'pg_toast%' and nspname not like 'pg_temp_%'
	), relations as (
		select c.oid, n.nspname, c.relname, c.relkind from pg_class c join namespaces n on n.oid = c.relnamespace
	), tables as (
		select * from relations where relkind in ('r', 'p', 'f')
	), standalone_types as (
		select t.*, n.nspname from pg_type t join namespaces n on n.oid = t.typnamespace
		left join relations r on r.oid = t.typrelid
		where (t.typrelid = 0 or r.relkind = 'c')
			and not exists (select 1 from pg_type element where element.typarray = t.oid)
	), definitions as (
		select jsonb_build_array('table', nspname, relname, relkind) as definition from tables
		union all
		select jsonb_build_array('column', r.nspname, r.relname, a.attname, format_type(a.atttypid, a.atttypmod),
			pg_get_expr(d.adbin, d.adrelid), a.attnotnull, a.attidentity, a.attgenerated,
			case when r.relkind = 'c' then a.attnum end)
		from relations r join pg_attribute a on a.attrelid = r.oid
		left join pg_attrdef d on d.adrelid = r.oid and d.adnum = a.attnum
		where r.relkind in ('r', 'p', 'f', 'v', 'm', 'c') and a.attnum > 0 and not a.attisdropped
		union all
		select jsonb_build_array('index', r.nspname, r.relname, c.relname, pg_get_indexdef(c.oid), i.indisvalid, i.indisready)
		from relations r join pg_index i on i.indrelid = r.oid join pg_class c on c.oid = i.indexrelid
		union all
		select jsonb_build_array('constraint', t.nspname, t.relname, c.conname, pg_get_constraintdef(c.oid), c.convalidated)
		from tables t join pg_constraint c on c.conrelid = t.oid
		union all
		select jsonb_build_array('trigger', r.nspname, r.relname, t.tgname, pg_get_triggerdef(t.oid), t.tgenabled)
		from relations r join pg_trigger t on t.tgrelid = r.oid where not t.tgisinternal
		union all
		select jsonb_build_array('function', n.nspname, p.proname, pg_get_function_identity_arguments(p.oid), pg_get_functiondef(p.oid))
		from namespaces n join pg_proc p on p.pronamespace = n.oid where p.prokind in ('f', 'p', 'w')
		union all
		select jsonb_build_array('view', nspname, relname, relkind, pg_get_viewdef(oid))
		from relations where relkind in ('v', 'm')
		union all
		select jsonb_build_array('sequence', r.nspname, r.relname, format_type(s.seqtypid, null),
			s.seqstart, s.seqincrement, s.seqmin, s.seqmax, s.seqcache, s.seqcycle,
			owner.nspname, owner.relname, a.attname, d.deptype)
		from relations r join pg_sequence s on s.seqrelid = r.oid
		left join pg_depend d on d.classid = 'pg_class'::regclass and d.objid = r.oid and d.objsubid = 0
			and d.refclassid = 'pg_class'::regclass and d.refobjsubid > 0 and d.deptype in ('a', 'i')
		left join relations owner on owner.oid = d.refobjid
		left join pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid
		union all
		select jsonb_build_array('type', t.nspname, t.typname, t.typtype, format_type(t.typbasetype, t.typtypmod),
			t.typnotnull, t.typdefault, t.typcollation::regcollation::text,
			(select array_agg(e.enumlabel order by e.enumsortorder) from pg_enum e where e.enumtypid = t.oid),
			t.typlen, t.typbyval, t.typalign, t.typstorage, t.typcategory, t.typispreferred, t.typdelim,
			t.typinput::regprocedure::text, t.typoutput::regprocedure::text, t.typreceive::regprocedure::text,
			t.typsend::regprocedure::text, t.typmodin::regprocedure::text, t.typmodout::regprocedure::text,
			t.typanalyze::regprocedure::text, t.typsubscript::regprocedure::text)
		from standalone_types t
		union all
		select jsonb_build_array('range', t.nspname, t.typname, r.rngsubtype::regtype::text,
			r.rngcollation::regcollation::text, n.nspname, o.opcname, r.rngcanonical::regprocedure::text,
			r.rngsubdiff::regprocedure::text, r.rngmultitypid::regtype::text)
		from standalone_types t join pg_range r on r.rngtypid = t.oid
		join pg_opclass o on o.oid = r.rngsubopc join pg_namespace n on n.oid = o.opcnamespace
		union all
		select jsonb_build_array('domain constraint', t.nspname, t.typname, c.conname, pg_get_constraintdef(c.oid), c.convalidated)
		from standalone_types t join pg_constraint c on c.contypid = t.oid
	) select definition::text from definitions where exists (select 1 from tables)
	order by definition::text collate "C"`
	definitions := rowsAsText(t, store, query)
	if len(definitions) == 0 {
		t.Fatal("schema comparison read no table definitions")
	}
	return definitions
}
