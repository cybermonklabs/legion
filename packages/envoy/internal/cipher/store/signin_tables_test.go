package store_test

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lastUnmarked is the last migration that was released before a change of a sign-in's table had to be one
// query. A released migration keeps its text.
const lastUnmarked = 76

// changedBy names the tables of a sign-in that migration changes: those that its text names, and those that it locks
// when it runs, since a text can hide a change in a quoted statement.
func changedBy(t *testing.T, st *store.Store, migration pgmigrate.Migration) (changed []string) {
	t.Helper()
	tx, err := st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(testwait.Context(t)) }()
	named, err := pgmigrate.FirstLockTables(t.Context(), tx, migration.SQL)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range named {
		changed = append(changed, strings.Trim(table.Qualified[strings.LastIndex(table.Qualified, ".")+1:], `"`))
	}
	if !migration.NonTransactional {
		if _, err := tx.Exec(t.Context(), migration.SQL); err != nil {
			t.Fatalf("%s: %v", migration.Name, err)
		}
		rows, err := tx.Query(t.Context(), `select relname::text from pg_locks l join pg_class c on c.oid = l.relation where l.pid = pg_backend_pid() and l.mode = 'AccessExclusiveLock'`)
		if err != nil {
			t.Fatal(err)
		}
		locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		changed = append(changed, locked...)
	}
	slices.Sort(changed)
	return slices.DeleteFunc(slices.Compact(changed), func(name string) bool { return !slices.Contains(storetest.SignInTables, name) })
}

func holdsUpSignIns(t *testing.T, st *store.Store, files fs.FS) (holding []string) {
	t.Helper()
	migrations, err := pgmigrate.Load(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	upTo := fstest.MapFS{}
	for _, migration := range migrations {
		if migration.Version > lastUnmarked {
			if !migration.OneQuery {
				for _, name := range changedBy(t, st, migration) {
					holding = append(holding, migration.Name+" changes "+name)
				}
			}
		}
		text, err := fs.ReadFile(files, "migrations/"+migration.Name)
		if err != nil {
			t.Fatal(err)
		}
		upTo["migrations/"+migration.Name] = &fstest.MapFile{Data: text}
		if migration.Version >= lastUnmarked {
			if err := st.MigrateSet(testwait.Context(t), store.MigrationSet{Files: upTo, Table: store.OwnMigrations.Table}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return holding
}

func TestAChangeOfATableThatASignInReadsIsOneQuery(t *testing.T) {
	t.Parallel()
	open := func() *store.Store {
		st, err := store.Open(t.Context(), storetest.DatabaseURL(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Pool.Close)
		st.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))
		return st
	}
	if holding := holdsUpSignIns(t, open(), store.OwnMigrations.Files); len(holding) > 0 {
		t.Errorf("each sign-in at the hub waits while the runner goes on to its next statement, since these migrations have no first line %q: %q", pgmigrate.OneQueryMarker, holding)
	}

	files := fstest.MapFS{}
	names, err := fs.Glob(store.OwnMigrations.Files, "migrations/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		text, err := fs.ReadFile(store.OwnMigrations.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = &fstest.MapFile{Data: text}
	}
	for name, text := range map[string]string{
		"9001_column.up.sql":        "alter table oauth_access_tokens add column example text",
		"9002_marked.up.sql":        pgmigrate.OneQueryMarker + "\nalter table oauth_access_tokens add column marked text",
		"9003_index.up.sql":         "create index example_tokens on oauth_access_tokens (example)",
		"9004_drop.up.sql":          "drop index example_tokens",
		"9005_another_table.up.sql": "alter table session_wakes add column example text",
		"9006_hidden.up.sql":        "do $$ begin execute 'alter table oauth_access_tokens add column hidden text'; end $$",
	} {
		files["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
	}
	want := []string{"9001_column.up.sql changes oauth_access_tokens", "9003_index.up.sql changes oauth_access_tokens", "9004_drop.up.sql changes oauth_access_tokens", "9006_hidden.up.sql changes oauth_access_tokens"}
	if got := holdsUpSignIns(t, open(), files); !slices.Equal(got, want) {
		t.Errorf("the examples that hold up sign-ins are %q, want %q", got, want)
	}
}
