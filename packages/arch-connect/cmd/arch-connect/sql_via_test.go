package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func fixtureFiles(t *testing.T, files map[string]string) *world {
	t.Helper()
	dir := t.TempDir()
	files = maps.Clone(files)
	files["go.mod"] = "module example.org/fixture\n\ngo 1.27.3\n"
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func uses(r row) []string {
	var out []string
	for _, v := range r.Via {
		out = append(out, v.Role+" "+v.Name)
	}
	slices.Sort(out)
	return out
}

func rowAt(t *testing.T, rows []row, expr string) row {
	t.Helper()
	for _, r := range rows {
		if r.From[0].Expr == expr {
			return r
		}
	}
	t.Fatalf("no SQL row at %q", expr)
	return row{}
}

func TestSQLViaSeparatesWriteTargetsFromReads(t *testing.T) {
	w := fixture(t, "", `
import "database/sql"
func send(db *sql.DB) {
	db.Exec("insert into archive (id) select id from issues where id in (select issue from claims)")
	db.Exec("update issues set title = d.title from drafts d where d.id = issues.id")
	db.Exec("delete from claims using issues where claims.issue = issues.id")
	db.Exec("with moved as (delete from queue returning id) insert into done (id) select id from moved")
	db.Exec("with recent as (select id from events) select * from recent join people on true")
	db.Exec("truncate staging")
}
`)
	want := map[string][]string{
		`db.Exec("insert into archive (id) select id from issues where id in (select issue from claims)")`:     {"read claims", "read issues", "write archive"},
		`db.Exec("update issues set title = d.title from drafts d where d.id = issues.id")`:                    {"read drafts", "write issues"},
		`db.Exec("delete from claims using issues where claims.issue = issues.id")`:                            {"read issues", "write claims"},
		`db.Exec("with moved as (delete from queue returning id) insert into done (id) select id from moved")`: {"write done", "write queue"},
		`db.Exec("with recent as (select id from events) select * from recent join people on true")`:           {"read events", "read people"},
		`db.Exec("truncate staging")`: {"write staging"},
	}
	rows := w.sql()
	for expr, roles := range want {
		r := rowAt(t, rows, expr)
		if got := uses(r); !slices.Equal(got, roles) {
			t.Errorf("%s: via %v, want %v", expr, got, roles)
		}
		for _, v := range r.Via {
			if v.Medium != "postgres" || v.How == "" {
				t.Errorf("%s: via %+v lacks medium postgres or how", expr, v)
			}
		}
	}
}

func TestSQLViaNamesRuntimeStatementWithConstantTable(t *testing.T) {
	w := fixture(t, "", `
import "database/sql"
const table = "audit.events"
func purge(db *sql.DB, ids string) { db.Exec("delete from " + table + " where id in (" + ids + ")") }
func pick(db *sql.DB, name string) { db.Query("select * from " + name) }
`)
	rows := w.sql()
	purge := rowAt(t, rows, `db.Exec("delete from " + table + " where id in (" + ids + ")")`)
	if got := uses(purge); !slices.Equal(got, []string{"write audit.events"}) || purge.Name != "(runtime statement)" {
		t.Errorf("constant table in a runtime statement: name %q via %v", purge.Name, got)
	}
	pick := rowAt(t, rows, `db.Query("select * from " + name)`)
	if len(pick.Via) != 1 || pick.Via[0].Name != "" || !strings.Contains(pick.Via[0].Open, "table") {
		t.Errorf("runtime table name should stay open with a reason: %+v", pick.Via)
	}
}

var storeFixture = map[string]string{
	"store/store.go": `package store

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"
)

//go:embed migrations/*.up.sql
var migrationFiles embed.FS

//go:embed report.sql
var report string

func ReportLength() int { return len(report) }

type Store struct{ db *sql.DB }

func Open(dsn string) (*Store, error) {
	db, err := sql.Open("pgx", dsn)
	return &Store{db: db}, err
}

func (s *Store) Migrate(ctx context.Context) error {
	names, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		return err
	}
	for _, name := range names {
		text, err := fs.ReadFile(migrationFiles, name)
		if err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, string(text)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) InTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}
`,
	"store/migrations/20260101000000_widgets.up.sql": "create table widgets (id bigint primary key);\n" +
		"create table gadgets_old (id bigint);\n" +
		"alter table gadgets_old rename to gadgets;\n",
	"store/migrations/README.txt": "create table notes (id int);\n",
	"store/report.sql":            "create table phantom (id int);\n",
	"app/app.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

func Record(ctx context.Context, st *store.Store) error {
	return st.InTx(ctx, func(tx *sql.Tx) error { return insertWidget(ctx, tx) })
}

func insertWidget(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "insert into widgets (id) select id from gadgets")
	return err
}

func Orphan(ctx context.Context, tx *sql.Tx) { tx.ExecContext(ctx, "delete from widgets") }

func Direct(ctx context.Context, dsn string) {
	db, _ := sql.Open("pgx", dsn)
	db.ExecContext(ctx, "update widgets set id = 1")
}
`,
}

func TestSQLMigrationCreatesTablesInTheStoreTheyAreAppliedTo(t *testing.T) {
	w := fixtureFiles(t, storeFixture)
	var created []string
	for _, r := range w.sql() {
		for _, v := range r.Via {
			if v.Role != "create" && v.Role != "delete" {
				continue
			}
			at := r.From[0]
			created = append(created, at.File+":"+strconv.Itoa(at.Line)+" "+v.Role+" "+v.Name+" store="+v.Store+" group="+v.Group)
		}
	}
	slices.Sort(created)
	file := "store/migrations/20260101000000_widgets.up.sql"
	want := []string{
		file + ":1 create widgets store=store group=" + file,
		file + ":2 create gadgets_old store=store group=" + file,
		file + ":3 create gadgets store=store group=" + file,
		file + ":3 delete gadgets_old store=store group=" + file,
	}
	if !slices.Equal(created, want) {
		t.Fatalf("migration rows:\n%s\nwant:\n%s", strings.Join(created, "\n"), strings.Join(want, "\n"))
	}
}

func TestSQLStoreFollowsTheHandleThroughSSA(t *testing.T) {
	w := fixtureFiles(t, storeFixture)
	rows := w.sql()
	insert := rowAt(t, rows, `tx.ExecContext(ctx, "insert into widgets (id) select id from gadgets")`)
	file := "store/migrations/20260101000000_widgets.up.sql"
	if len(insert.Via) != 2 {
		t.Fatalf("insert via: %+v", insert.Via)
	}
	for _, v := range insert.Via {
		if v.Store != "store" || v.Group != file || v.Open != "" {
			t.Errorf("handle passed through the closure should reach the migrated store: %+v", v)
		}
	}
	orphan := rowAt(t, rows, `tx.ExecContext(ctx, "delete from widgets")`)
	if v := orphan.Via[0]; v.Store != "" || !strings.Contains(v.Open, "no static caller") {
		t.Errorf("a parameter nobody passes should leave the store open: %+v", v)
	}
	direct := rowAt(t, rows, `db.ExecContext(ctx, "update widgets set id = 1")`)
	if v := direct.Via[0]; v.Store != "" || !strings.Contains(v.Open, "sql.Open") {
		t.Errorf("a pool opened from a runtime DSN with no migration applied should leave the store open: %+v", v)
	}
}

func TestSQLUsesMarksTemporaryTables(t *testing.T) {
	got, err := sqlUses("create temporary table scratch (id int) on commit drop; create table kept (id int)")
	if err != nil {
		t.Fatal(err)
	}
	var hows []string
	for _, u := range got.uses {
		hows = append(hows, u.role+" "+u.name+": "+u.how)
	}
	slices.Sort(hows)
	if len(hows) != 2 || !strings.Contains(hows[1], "scratch") || !strings.Contains(hows[1], "temporary") || strings.Contains(hows[0], "temporary") {
		t.Errorf("a temporary table's create should say so, and only it: %q", hows)
	}
}
