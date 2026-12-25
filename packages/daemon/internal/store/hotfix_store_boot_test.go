package store

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
			const firstDeferred, lastDeferred, serial = 20261223023410, 20261224055525, 20261224064840
			dsn := earlySerialDatabase(t, firstDeferred, lastDeferred, serial)
			early := bootCandidateStore(t, dsn, "the store that recorded the serial migration early")
			assertMigrationRecords(t, early, "after candidate boot", 1, serial, firstDeferred, lastDeferred)
			assertBootSchema(t, early, want)
		})
	})
}

func migrateHotfixStore(t *testing.T, dsn string) {
	t.Helper()
	ctx := testwait.Context(t)
	const release = "aea36ec99c68ce8e9ec1291db2178b742bc6ef51"
	archive, err := zip.NewReader(bytes.NewReader(hotfixMigrationArchive), int64(len(hotfixMigrationArchive)))
	if err != nil {
		t.Fatalf("open v34.1.0 migration archive: %v", err)
	}
	if archive.Comment != release {
		t.Fatalf("v34.1.0 migration archive records Git commit %q, want %s", archive.Comment, release)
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

func earlySerialDatabase(t *testing.T, firstDeferred, lastDeferred, serial int) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("load candidate migrations for early serial replay: %v", err)
	}
	serialAt := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == serial })
	if serialAt < 0 {
		t.Fatalf("candidate does not embed serial migration %d for early replay", serial)
	}
	firstDeferredAt := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == firstDeferred })
	if firstDeferredAt < 1 {
		t.Fatalf("candidate migrations have no prefix before deferred migration %d", firstDeferred)
	}
	replay := slices.Concat(all[:firstDeferredAt], all[serialAt:serialAt+1])
	dsn := emptyDatabase(t)
	ctx := testwait.Context(t)
	store, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database for early serial replay: %v", err)
	}
	defer store.Close()
	if got, err := store.migrate(ctx, replay); err != nil || got != len(replay) {
		t.Fatalf("replay the prefix and early serial migration: applied %d of %d, error %v", got, len(replay), err)
	}
	assertMigrationRecords(t, store, "before candidate boot", 1, serial)
	assertMigrationRecords(t, store, "before candidate boot", 0, firstDeferred, lastDeferred)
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
	const query = `with tables as (
		select c.oid, n.nspname, c.relname, c.relkind from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p', 'f') and n.nspname not in ('pg_catalog', 'information_schema')
			and n.nspname not like 'pg_toast%' and n.nspname not like 'pg_temp_%'
	), definitions as (
		select jsonb_build_array('table', nspname, relname, relkind) as definition from tables
		union all
		select jsonb_build_array('column', t.nspname, t.relname, a.attname, format_type(a.atttypid, a.atttypmod),
			pg_get_expr(d.adbin, d.adrelid), a.attnotnull, a.attidentity, a.attgenerated)
		from tables t join pg_attribute a on a.attrelid = t.oid
		left join pg_attrdef d on d.adrelid = t.oid and d.adnum = a.attnum
		where a.attnum > 0 and not a.attisdropped
		union all
		select jsonb_build_array('index', t.nspname, t.relname, c.relname, pg_get_indexdef(c.oid), i.indisvalid, i.indisready)
		from tables t join pg_index i on i.indrelid = t.oid join pg_class c on c.oid = i.indexrelid
		union all
		select jsonb_build_array('constraint', t.nspname, t.relname, c.conname, pg_get_constraintdef(c.oid), c.convalidated)
		from tables t join pg_constraint c on c.conrelid = t.oid
	) select definition::text from definitions order by definition::text collate "C"`
	definitions := rowsAsText(t, store, query)
	if len(definitions) == 0 {
		t.Fatal("schema comparison read no table definitions")
	}
	return definitions
}
