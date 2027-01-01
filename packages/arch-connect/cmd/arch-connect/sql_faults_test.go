package main

import (
	"cmp"
	"encoding/json"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

func sqlModuleFiles(t *testing.T, module, deps string, files map[string]string) *world {
	t.Helper()
	dir := t.TempDir()
	all := map[string]string{"go.mod": "module " + module + "\n\ngo 1.27.3\n" + deps}
	for name, text := range files {
		all[name] = text
	}
	for name, text := range all {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if deps != "" {
		tidy := exec.Command("go", "mod", "tidy")
		tidy.Dir = dir
		tidy.Env = append(os.Environ(), "GOWORK=off")
		if log, err := tidy.CombinedOutput(); err != nil {
			t.Fatalf("resolve fixture dependencies: %v\n%s", err, log)
		}
	}
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func sqlCallAt(t *testing.T, w *world, expr string) ssa.CallInstruction {
	t.Helper()
	for _, c := range w.calls {
		if at, ok := w.site(c.Pos(), ""); ok && at.Expr == expr {
			return c
		}
	}
	t.Fatalf("no call %q", expr)
	return nil
}

// A store's path, once found, is never rewritten by a later trace that reaches the same value
// from another caller: each row's how names only the steps of its own handle.
func TestSQLStoreHowIsNotRewrittenByAnotherRowsTrace(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/shared.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

func save(ctx context.Context, tx *sql.Tx) { tx.ExecContext(ctx, "insert into widgets (id) values (71)") }

func Keep(ctx context.Context, st *store.Store) error {
	return st.InTx(ctx, func(tx *sql.Tx) error {
		save(ctx, tx)
		_, err := tx.ExecContext(ctx, "delete from gadgets where id = 72")
		return err
	})
}
`}))
	s := w.stores()
	first := s.storeOf(sqlCallAt(t, w, `tx.ExecContext(ctx, "insert into widgets (id) values (71)")`))
	second := s.storeOf(sqlCallAt(t, w, `tx.ExecContext(ctx, "delete from gadgets where id = 72")`))
	if first.found["store"] == "" || second.found["store"] == "" {
		t.Fatalf("both statements reach the store: %+v / %+v", first, second)
	}
	if how := second.found["store"]; strings.Contains(how, "save") {
		t.Errorf("the second row's path names the first row's helper:\n%s", how)
	}
	again := s.storeOf(sqlCallAt(t, w, `tx.ExecContext(ctx, "insert into widgets (id) values (71)")`))
	if again.found["store"] != first.found["store"] {
		t.Errorf("tracing a row twice changed its path:\n%s\n%s", first.found["store"], again.found["store"])
	}
}

// A value traced while a caller of its own is still being traced (a cycle of calls) gets only part
// of its answer; that part is not kept for the next row.
func TestSQLStoreKeepsNoPartAnswerOfACycle(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/cycle.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

func first(ctx context.Context, db *sql.DB, n int) {
	db.ExecContext(ctx, "delete from widgets where id = 61")
	if n > 0 {
		second(ctx, db, n-1)
	}
}

func second(ctx context.Context, db *sql.DB, n int) {
	db.ExecContext(ctx, "delete from widgets where id = 62")
	if n > 0 {
		first(ctx, db, n-1)
	}
}

func Entry(ctx context.Context, st *store.Store) { first(ctx, st.DB(), 3) }
`}))
	s := w.stores()
	one := s.storeOf(sqlCallAt(t, w, `db.ExecContext(ctx, "delete from widgets where id = 61")`))
	two := s.storeOf(sqlCallAt(t, w, `db.ExecContext(ctx, "delete from widgets where id = 62")`))
	if one.found["store"] == "" || two.found["store"] == "" {
		t.Errorf("both statements of the cycle reach the store whatever the order: %+v / %+v", one, two)
	}
}

// The open reason names the call that made the handle, not a call that made a string the handle
// was opened from, and a handle made from another handle keeps that handle's reason.
func TestSQLStoreOpenNamesTheCallThatMadeTheHandle(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/open.go": `package app

import (
	"context"
	"database/sql"
	"os"
	"strings"
)

func Settings(ctx context.Context) {
	db, _ := sql.Open("pgx", strings.TrimSpace(os.Getenv("WIDGETS_URL")))
	db.ExecContext(ctx, "delete from widgets where id = 81")
}

func Pooled(ctx context.Context, pool *sql.DB) {
	tx, _ := pool.BeginTx(ctx, nil)
	tx.ExecContext(ctx, "delete from widgets where id = 82")
}
`}))
	rows := w.sql()
	if v := storeOfRow(t, rows, `db.ExecContext(ctx, "delete from widgets where id = 81")`); !strings.Contains(v.Open, "database/sql.Open") || strings.Contains(v.Open, "strings.") || strings.Contains(v.Open, "os.Getenv") {
		t.Errorf("the handle is opened by sql.Open: %q", v.Open)
	}
	if v := storeOfRow(t, rows, `tx.ExecContext(ctx, "delete from widgets where id = 82")`); !strings.Contains(v.Open, "no static caller") || strings.Contains(v.Open, "opened by") {
		t.Errorf("a transaction begun on a parameter keeps the parameter's reason: %q", v.Open)
	}
}

// A schema-qualified public table is the table an unqualified statement names.
func TestSQLPublicTableIsTheUnqualifiedTable(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{
		"store/migrations/20260102000000_sprockets.up.sql": "create table public.sprockets (id int);\n",
		"app/sprockets.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

func Sprockets(ctx context.Context, st *store.Store) error {
	return st.InTx(ctx, func(tx *sql.Tx) error {
		tx.ExecContext(ctx, "insert into sprockets (id) select id from public.widgets")
		_, err := tx.ExecContext(ctx, "delete from public.sprockets")
		return err
	})
}
`}))
	rows := w.sql()
	var created []string
	for _, r := range rows {
		for _, v := range r.Via {
			if v.Role == "create" && strings.Contains(v.Name, "sprockets") {
				created = append(created, v.Name+" group="+v.Group)
			}
		}
	}
	if want := []string{"sprockets group=store/migrations/20260102000000_sprockets.up.sql"}; !slices.Equal(created, want) {
		t.Errorf("created %v, want %v", created, want)
	}
	insert := rowAt(t, rows, `tx.ExecContext(ctx, "insert into sprockets (id) select id from public.widgets")`)
	if got := uses(insert); !slices.Equal(got, []string{"read widgets", "write sprockets"}) {
		t.Errorf("insert uses %v", got)
	}
	for _, v := range insert.Via {
		if v.Group == "" || !strings.HasPrefix(v.Group, "store/migrations/") {
			t.Errorf("the table is the one the migrations create: %+v", v)
		}
	}
	if got := uses(rowAt(t, rows, `tx.ExecContext(ctx, "delete from public.sprockets")`)); !slices.Equal(got, []string{"write sprockets"}) {
		t.Errorf("delete uses %v", got)
	}
}

// A relation the PostgreSQL server keeps (a system catalog or view) is no table:
// the parser's schema decides, not the name's prefix. A name in pg_catalog or
// information_schema, or an unqualified name that resolves in pg_catalog, is the server's; a name
// in another schema, or an unqualified one pg_catalog does not hold, is a store's table whatever
// its prefix.
func TestSQLServerCatalogIsResolvedByTheParsersSchema(t *testing.T) {
	got, err := sqlUses("select 1 from pg_catalog.pg_jobs, pg_jobs, information_schema.columns, columns, pg_locks, audit.pg_class")
	if err != nil {
		t.Fatal(err)
	}
	catalog := map[string]bool{}
	for _, u := range got.uses {
		catalog[u.name] = u.catalog
	}
	want := map[string]bool{"pg_catalog.pg_jobs": true, "pg_jobs": false, "information_schema.columns": true, "columns": false, "pg_locks": true, "audit.pg_class": false}
	if !maps.Equal(catalog, want) {
		t.Errorf("catalog flags %v, want %v", catalog, want)
	}
}

// A read of relations the server keeps is a quiet read of the server: no via names them as
// tables. The statement's store tables keep their vias and say it in their how; a statement that
// reads only such relations is a call with no table. A store table whose name starts with pg_ is
// still a table.
func TestSQLServerCatalogReadIsAQuietReadNotATable(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{
		"store/migrations/20260301000000_jobs.up.sql": "create table pg_jobs (id bigint);\n",
		"app/catalog.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

func Catalog(ctx context.Context, st *store.Store) error {
	return st.InTx(ctx, func(tx *sql.Tx) error {
		tx.ExecContext(ctx, "select c.relname from pg_class c join information_schema.tables t on t.table_name = c.relname join widgets w on w.id::text = c.relname")
		tx.ExecContext(ctx, "select c.relname from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace")
		_, err := tx.ExecContext(ctx, "select id from pg_jobs")
		return err
	})
}
`}))
	rows := w.sql()
	mixed := rowAt(t, rows, `tx.ExecContext(ctx, "select c.relname from pg_class c join information_schema.tables t on t.table_name = c.relname join widgets w on w.id::text = c.relname")`)
	if got := uses(mixed); !slices.Equal(got, []string{"read widgets"}) {
		t.Errorf("a statement's catalogs give no via: %v", got)
	} else if how := mixed.Via[0].How; !strings.Contains(how, "system catalog: the statement reads information_schema.tables (read), pg_class (read)") {
		t.Errorf("the table's via says which catalogs the statement reads: %s", how)
	}
	only := rowAt(t, rows, `tx.ExecContext(ctx, "select c.relname from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace")`)
	if len(only.Via) != 1 || only.Via[0].Name != "" || only.Via[0].Role != "call" || only.Via[0].Store != "store" ||
		!strings.Contains(only.Via[0].Open, "quiet read of the server") || !strings.Contains(only.Via[0].How, "pg_catalog.pg_class (read), pg_catalog.pg_namespace (read)") {
		t.Errorf("a catalog-only statement is a call with no table, on its store: %+v", only.Via)
	}
	if got := uses(rowAt(t, rows, `tx.ExecContext(ctx, "select id from pg_jobs")`)); !slices.Equal(got, []string{"read pg_jobs"}) {
		t.Errorf("a store table named pg_jobs is a table: %v", got)
	}
}

// Of two baselines the runner applies only the newest, and only to an empty version table: the
// older one gives no row, and the newest one's rows say it is a baseline.
func TestSQLOnlyTheNewestBaselineIsApplied(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{
		"store/migrations/20260201000000_baseline.up.sql": "-- pgmigrate:baseline\ncreate table old_parts (id int);\n",
		"store/migrations/20260301000000_baseline.up.sql": "-- pgmigrate:baseline\ncreate table new_parts (id int);\n",
	}))
	created := map[string]string{}
	for _, r := range w.sql() {
		if r.Join.By != "migration" {
			continue
		}
		for _, v := range r.Via {
			created[v.Name] = v.How
		}
	}
	if _, ok := created["old_parts"]; ok {
		t.Errorf("the older baseline is never applied by a full run: %v", created)
	}
	if how, ok := created["new_parts"]; !ok || !strings.Contains(how, "baseline") {
		t.Errorf("the newest baseline's rows say it is one: %q", how)
	}
	if _, ok := created["widgets"]; !ok {
		t.Errorf("an ordinary file still gives its rows: %v", created)
	}
}

// A migration row has one end per function that applies its set, each placed by that function.
func TestSQLMigrationRowHasAnEndPerApplyingFunction(t *testing.T) {
	files := map[string]string{
		"store/store.go": `package store

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"
)

//go:embed migrations/*.up.sql
var migrationFiles embed.FS

type Store struct{ db *sql.DB }

func load() []string {
	names, _ := fs.Glob(migrationFiles, "migrations/*.up.sql")
	var out []string
	for _, name := range names {
		text, _ := fs.ReadFile(migrationFiles, name)
		out = append(out, string(text))
	}
	return out
}

func (s *Store) apply(ctx context.Context, statements []string) error {
	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Migrate(ctx context.Context) error { return s.apply(ctx, load()) }

func (s *Store) MigrateForServing(ctx context.Context) error { return s.apply(ctx, load()) }

func (s *Store) Count() int { return len(load()) }
`,
		"store/migrations/1_widgets.up.sql": "create table widgets (id int);\n",
	}
	w := fixtureFiles(t, files)
	var migration *row
	rows := w.sql()
	for i := range rows {
		if rows[i].Join.By == "migration" {
			migration = &rows[i]
		}
	}
	if migration == nil {
		t.Fatal("no migration row")
	}
	var symbols []string
	for _, e := range migration.From {
		if e.File != "store/migrations/1_widgets.up.sql" || e.Line != 1 || e.Expr != "create table widgets (id int)" {
			t.Errorf("each end is the statement in the file: %+v", e)
		}
		symbols = append(symbols, e.Symbol)
	}
	want := []string{"(*example.org/fixture/store.Store).Migrate", "(*example.org/fixture/store.Store).MigrateForServing"}
	if !slices.Equal(symbols, want) {
		t.Errorf("ends placed by %v, want %v", symbols, want)
	}
	if v := migration.Via[0]; !strings.Contains(v.How, "store.migrationFiles") {
		t.Errorf("the how names the embedded set: %q", v.How)
	}
}

// The functions that apply a set are those of the set's own package that pass the set's text on to
// the database: not a function elsewhere that gets the text back from the package, and not one that
// reads only another field of the struct holding the set (the version table's name).
func TestSQLMigrationAppliersAreTheSetsOwnPackagesFunctionsThatRunItsText(t *testing.T) {
	files := map[string]string{
		"store/store.go": `package store

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"
)

//go:embed migrations/*.up.sql
var migrationFiles embed.FS

type MigrationSet struct {
	Files embed.FS
	Table string
}

var own = MigrationSet{Files: migrationFiles, Table: "versions"}

type Store struct{ DB *sql.DB }

func (s *Store) Migrate(ctx context.Context) error { return s.apply(ctx, own) }

func (s *Store) apply(ctx context.Context, set MigrationSet) error {
	names, _ := fs.Glob(set.Files, "migrations/*.up.sql")
	for _, name := range names {
		text, _ := fs.ReadFile(set.Files, name)
		if _, err := s.DB.ExecContext(ctx, string(text)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CheckVersions(ctx context.Context) error { return s.check(ctx, own) }

func (s *Store) check(ctx context.Context, set MigrationSet) error {
	return s.DB.QueryRowContext(ctx, "select version from "+set.Table).Err()
}

func Text(name string) string {
	text, _ := fs.ReadFile(migrationFiles, "migrations/"+name)
	return string(text)
}
`,
		"store/migrations/1_widgets.up.sql": "create table widgets (id int);\n",
		"app/app.go": `package app

import (
	"context"

	"example.org/fixture/store"
)

func Widen(ctx context.Context, st *store.Store) error {
	_, err := st.DB.ExecContext(ctx, store.Text("1_widgets.up.sql"))
	return err
}
`,
	}
	w := fixtureFiles(t, files)
	var symbols []string
	for _, r := range w.sql() {
		if r.Join.By != "migration" {
			continue
		}
		for _, e := range r.From {
			symbols = append(symbols, e.Symbol)
		}
	}
	if want := []string{"(*example.org/fixture/store.Store).Migrate"}; !slices.Equal(symbols, want) {
		t.Errorf("migration ends placed by %v, want %v", symbols, want)
	}
}

// A store whose migrations live in a package of their own: the store's package's function that
// gets the set from there and applies it is the applier.
func TestSQLMigrationAppliedFromASubpackageEndsAtTheStoresFunction(t *testing.T) {
	files := map[string]string{
		"store/migrations/embed.go": `package migrations

import (
	"embed"
	"io/fs"
)

//go:embed *.up.sql
var files embed.FS

func All() []string {
	names, _ := fs.Glob(files, "*.up.sql")
	var out []string
	for _, name := range names {
		text, _ := fs.ReadFile(files, name)
		out = append(out, string(text))
	}
	return out
}
`,
		"store/migrations/1_widgets.up.sql": "create table widgets (id int);\n",
		"store/store.go": `package store

import (
	"context"
	"database/sql"

	"example.org/fixture/store/migrations"
)

type Store struct{ db *sql.DB }

func (s *Store) Migrate(ctx context.Context) error {
	for _, statement := range migrations.All() {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
`,
	}
	w := fixtureFiles(t, files)
	var symbols []string
	var stores []string
	for _, r := range w.sql() {
		if r.Join.By != "migration" {
			continue
		}
		for _, e := range r.From {
			symbols = append(symbols, e.Symbol)
		}
		stores = append(stores, r.Via[0].Store)
	}
	if want := []string{"(*example.org/fixture/store.Store).Migrate"}; !slices.Equal(symbols, want) {
		t.Errorf("migration ends placed by %v, want %v (stores %v)", symbols, want, stores)
	}
}

const sqlWriteBatchFixture = `package store

import (
	"context"
	"embed"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.up.sql
var migrationFiles embed.FS

type Store struct{ Pool *pgxpool.Pool }

func (s *Store) Migrate(ctx context.Context) error {
	names, _ := fs.Glob(migrationFiles, "migrations/*.up.sql")
	for _, name := range names {
		text, _ := fs.ReadFile(migrationFiles, name)
		if _, err := s.Pool.Exec(ctx, string(text)); err != nil {
			return err
		}
	}
	return nil
}

type WriteBatch struct{ batch pgx.Batch }

func (b *WriteBatch) Queue(what, sql string, args ...any) { b.batch.Queue(sql, args...) }

func (b *WriteBatch) Send(ctx context.Context, tx pgx.Tx) error {
	return tx.SendBatch(ctx, &b.batch).Close()
}

func RunWrite(ctx context.Context, tx pgx.Tx, write func(*WriteBatch) error) error {
	var batch WriteBatch
	if err := write(&batch); err != nil {
		return err
	}
	return batch.Send(ctx, tx)
}
`

// A queued statement runs where its batch is sent: the end is the send, or the call that hands the
// queuing function to the code that sends its batch.
func TestSQLBatchStatementEndsAtItsSend(t *testing.T) {
	w := sqlModuleFiles(t, "github.com/sjawhar/envoy", "\nrequire github.com/jackc/pgx/v5 v5.13.0\n", map[string]string{
		"internal/dispatch/store/store.go":                    sqlWriteBatchFixture,
		"internal/dispatch/store/migrations/1_widgets.up.sql": "create table widgets (id int);\n",
		"internal/app/app.go": `package app

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func Direct(ctx context.Context, st *store.Store) error {
	b := &pgx.Batch{}
	b.Queue("insert into widgets (id) values (91)")
	return st.Pool.SendBatch(ctx, b).Close()
}

func Written(ctx context.Context, st *store.Store) error {
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("save", "delete from widgets where id = 92")
		return nil
	})
}

func Unsent(st *store.Store) *pgx.Batch {
	b := &pgx.Batch{}
	b.Queue("update widgets set id = 93")
	return b
}
`,
	})
	rows := w.sql()
	byName := map[string]row{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	direct, ok := byName["insert into widgets (id) values (91)"]
	if !ok {
		t.Fatal("no row for the directly sent batch")
	}
	if e := direct.From[0]; len(direct.From) != 1 || e.Expr != "st.Pool.SendBatch(ctx, b)" || e.Symbol != "github.com/sjawhar/envoy/internal/app.Direct" {
		t.Errorf("the queued statement ends at the batch's send: %+v", direct.From)
	}
	if v := direct.Via[0]; v.Store != "internal/dispatch/store" || v.Name != "widgets" || v.Role != "write" || !strings.Contains(v.How, "queued") {
		t.Errorf("direct via: %+v", v)
	}
	written, ok := byName["delete from widgets where id = 92"]
	if !ok {
		t.Fatal("no row for the statement written through RunWrite")
	}
	if e := written.From[0]; len(written.From) != 1 || !strings.HasPrefix(e.Expr, "store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {") || e.Symbol != "github.com/sjawhar/envoy/internal/app.Written" {
		t.Errorf("a statement queued by a function handed to RunWrite ends at that RunWrite call: %+v", written.From)
	}
	if v := written.Via[0]; v.Store != "internal/dispatch/store" || v.Name != "widgets" || v.Role != "write" {
		t.Errorf("written via: %+v", v)
	}
	unsent, ok := byName["update widgets set id = 93"]
	if !ok {
		t.Fatal("no row for the batch no call sends")
	}
	if e := unsent.From[0]; len(unsent.From) != 1 || e.Expr != `b.Queue("update widgets set id = 93")` {
		t.Errorf("a statement whose send is not found keeps its queue call as the end: %+v", unsent.From)
	}
	if v := unsent.Via[0]; !strings.Contains(v.Open, "sends the batch") {
		t.Errorf("and says the end is not the send: %+v", v)
	}
}

// Statements queued into one batch share the send as their end; each keeps a row of its own when
// the generator merges rows that compare equal.
func TestSQLBatchStatementsSentTogetherKeepTheirRows(t *testing.T) {
	w := sqlModuleFiles(t, "github.com/sjawhar/envoy", "\nrequire github.com/jackc/pgx/v5 v5.13.0\n", map[string]string{
		"internal/app/app.go": `package app

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func Both(ctx context.Context, conn *pgx.Conn, table string) error {
	b := &pgx.Batch{}
	b.Queue("delete from " + table)
	b.Queue("update " + table + " set id = 1")
	return conn.SendBatch(ctx, b).Close()
}
`,
	})
	rows := w.sql()
	slices.SortFunc(rows, compareRows)
	rows = slices.CompactFunc(rows, func(a, b row) bool { return compareRows(a, b) == 0 })
	var sent []string
	for _, r := range rows {
		if r.From[0].Expr == "conn.SendBatch(ctx, b)" {
			sent = append(sent, r.Via[0].How)
		}
	}
	if len(sent) != 2 {
		t.Errorf("want a row for each of the two queued statements, got %d: %q", len(sent), sent)
	}
}

// A batch is sent through any type with a SendBatch method, and a batch a function returns is sent
// where its callers send what they get back.
func TestSQLBatchSentThroughAnInterfaceOrByTheCallerItIsReturnedTo(t *testing.T) {
	w := sqlModuleFiles(t, "github.com/sjawhar/envoy", "\nrequire github.com/jackc/pgx/v5 v5.13.0\n", map[string]string{
		"internal/dispatch/store/store.go":                    sqlWriteBatchFixture,
		"internal/dispatch/store/migrations/1_widgets.up.sql": "create table widgets (id int);\n",
		"internal/app/app.go": `package app

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Sender interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

func Through(ctx context.Context, conn Sender) error {
	b := &pgx.Batch{}
	b.Queue("insert into widgets (id) values (94)")
	return conn.SendBatch(ctx, b).Close()
}

func Use(ctx context.Context, st *store.Store) error {
	return Through(ctx, st.Pool)
}

func read() *pgx.Batch {
	b := &pgx.Batch{}
	b.Queue("select id from widgets where id = 95")
	return b
}

func Returned(ctx context.Context, st *store.Store) error {
	return st.Pool.SendBatch(ctx, read()).Close()
}
`,
	})
	byName := map[string]row{}
	for _, r := range w.sql() {
		byName[r.Name] = r
	}
	for name, send := range map[string]string{
		"insert into widgets (id) values (94)": "conn.SendBatch(ctx, b)",
		"select id from widgets where id = 95": "st.Pool.SendBatch(ctx, read())",
	} {
		r, ok := byName[name]
		if !ok {
			t.Errorf("no row for %q", name)
			continue
		}
		if len(r.From) != 1 || r.From[0].Expr != send {
			t.Errorf("%q ends at %+v, want %s", name, r.From, send)
		}
		if v := r.Via[0]; v.Store != "internal/dispatch/store" || v.Name != "widgets" {
			t.Errorf("%q: the store of the handle that sends the batch: %+v", name, v)
		}
	}
}

// A closure handed to a shared helper takes its handle through the call that handed it over, not
// through another caller of the helper; and a field read from a struct literal follows the value
// stored in that field (the transaction BeginTx made), not another field of the literal.
func TestSQLStorePathGoesThroughTheCallThatPassedTheClosure(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/app.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

type scope struct {
	tx *sql.Tx
	db *sql.DB
}

func Transact(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	return transactRaw(ctx, db, fn)
}

func transactRaw(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	sc := &scope{tx: tx, db: db}
	return fn(sc.tx)
}

func Elsewhere(ctx context.Context, st *store.Store) error {
	return Transact(ctx, st.DB(), func(tx *sql.Tx) error { return nil })
}

func Save(ctx context.Context, st *store.Store) error {
	return Transact(ctx, st.DB(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from widgets where id = 96")
		return err
	})
}
`}))
	v := storeOfRow(t, w.sql(), `tx.ExecContext(ctx, "delete from widgets where id = 96")`)
	if v.Store != "store" {
		t.Fatalf("store: %+v", v)
	}
	if !strings.Contains(v.How, "app/app.go:33") || strings.Contains(v.How, "app/app.go:29") {
		t.Errorf("the path goes through Save's call of Transact (app.go:33), not Elsewhere's (app.go:29): %s", v.How)
	}
	if !strings.Contains(v.How, "BeginTx") || strings.Contains(v.How, "field db of *app.scope") {
		t.Errorf("field tx holds the transaction BeginTx made, not field db: %s", v.How)
	}
}

// The same through three helpers and a local the helper's deferred rollback captures: the frames
// of the calls that passed the closure hold through the local's stores.
func TestSQLStorePathKeepsTheCallsThatPassedTheClosureThroughALocal(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/app.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

type scope struct {
	tx *sql.Tx
	db *sql.DB
}

func Transact(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	return transactRaw(ctx, db, fn)
}

func transactRaw(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) (err error) {
	var tx *sql.Tx
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tx.Rollback()
		}
	}()
	sc := &scope{tx: tx, db: db}
	return runWrite(sc, fn)
}

func runWrite(sc *scope, fn func(*sql.Tx) error) error { return fn(sc.tx) }

func Elsewhere(ctx context.Context, st *store.Store) error {
	return Transact(ctx, st.DB(), func(tx *sql.Tx) error { return nil })
}

func Save(ctx context.Context, st *store.Store) error {
	return Transact(ctx, st.DB(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from widgets where id = 98")
		return err
	})
}
`}))
	v := storeOfRow(t, w.sql(), `tx.ExecContext(ctx, "delete from widgets where id = 98")`)
	if v.Store != "store" {
		t.Fatalf("store: %+v", v)
	}
	if !strings.Contains(v.How, "app/app.go:41") || strings.Contains(v.How, "app/app.go:37") {
		t.Errorf("the path goes through Save's call of Transact (app.go:41), not Elsewhere's (app.go:37): %s", v.How)
	}
}

// A function value that queues statements, handed to a sender from two places, ends at each
// place that hands it over.
func TestSQLBatchQueuedByAFunctionValueEndsAtEachHandOver(t *testing.T) {
	w := sqlModuleFiles(t, "github.com/sjawhar/envoy", "\nrequire github.com/jackc/pgx/v5 v5.13.0\n", map[string]string{
		"internal/dispatch/store/store.go":                    sqlWriteBatchFixture,
		"internal/dispatch/store/migrations/1_widgets.up.sql": "create table widgets (id int);\n",
		"internal/app/app.go": `package app

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type indexing struct{ id int }

func (ix indexing) Queue(b *store.WriteBatch) { b.Queue("index", "delete from widgets where id = 97") }

func write(ctx context.Context, tx pgx.Tx, queue func(*store.WriteBatch)) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queue(b)
		return nil
	})
}

func First(ctx context.Context, tx pgx.Tx) error {
	ix := indexing{id: 1}
	return write(ctx, tx, ix.Queue)
}

func Second(ctx context.Context, tx pgx.Tx) error {
	ix := indexing{id: 2}
	return write(ctx, tx, ix.Queue)
}
`,
	})
	var ends []string
	for _, r := range w.sql() {
		if r.Name != "delete from widgets where id = 97" {
			continue
		}
		for _, e := range r.From {
			ends = append(ends, e.Symbol)
		}
	}
	want := []string{"github.com/sjawhar/envoy/internal/app.First", "github.com/sjawhar/envoy/internal/app.Second"}
	if !slices.Equal(ends, want) {
		t.Errorf("ends %v, want %v", ends, want)
	}
}

// The loader adds files to the file set in no fixed order, so raw token.Pos values do not follow
// the source. Sorting by them put a row's ends, and the callers a trace visits first, in another
// order on each run.
func TestSQLSourceOrderIsTheFilesNotTheFileSets(t *testing.T) {
	fset := token.NewFileSet()
	b := fset.AddFile("/repo/b.go", -1, 100)
	a := fset.AddFile("/repo/a.go", -1, 100)
	s := &sqlStores{w: &world{fset: fset}}
	if got := s.cmpPos(a.Pos(50), b.Pos(5), "", ""); got >= 0 {
		t.Errorf("a.go offset 50 sorts after b.go offset 5 (%d): the order is the file set's, not the source's", got)
	}
	if got := s.cmpPos(b.Pos(5), b.Pos(50), "", ""); got >= 0 {
		t.Errorf("b.go offset 5 sorts after offset 50 (%d)", got)
	}
	if got := s.cmpPos(a.Pos(5), a.Pos(5), "f", "g"); got >= 0 {
		t.Errorf("one position: the names decide (%d)", got)
	}
}

// w.calls follows the map order of ssautil.AllFunctions, which changes from run to run. The stores
// visit the calls in source order, so the rows do not depend on it.
func TestSQLCallsAreVisitedInSourceOrder(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/app.go": `package app

import (
	"context"

	"example.org/fixture/store"
)

func One(ctx context.Context, st *store.Store) error {
	_, err := st.DB().ExecContext(ctx, "delete from widgets where id = 1")
	return err
}

func Two(ctx context.Context, st *store.Store) error {
	_, err := st.DB().ExecContext(ctx, "delete from widgets where id = 2")
	return err
}
`, "app/three.go": `package app

import (
	"context"

	"example.org/fixture/store"
)

func Three(ctx context.Context, st *store.Store) error {
	_, err := st.DB().ExecContext(ctx, "delete from widgets where id = 3")
	return err
}
`}))
	source := func(a, b ssa.CallInstruction) int {
		pa, pb := w.fset.PositionFor(a.Pos(), false), w.fset.PositionFor(b.Pos(), false)
		return cmp.Or(strings.Compare(pa.Filename, pb.Filename), cmp.Compare(pa.Offset, pb.Offset))
	}
	rows := func() string {
		out, err := json.Marshal(w.sql())
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	slices.SortFunc(w.calls, source)
	want := rows()
	slices.Reverse(w.calls)
	if s := w.stores(); !slices.IsSortedFunc(s.calls, source) {
		t.Errorf("the stores visit the calls in the order w.calls lists them, not in source order")
	}
	if got := rows(); got != want {
		t.Errorf("the rows change with the order of w.calls:\n%s\n%s", got, want)
	}
}

// A closure passed to Transact, which hands it on through two functions before calling it: the
// trace that follows Transact's body keeps the frame of each call on the way, so the handle
// transactRaw begins from is Save's, not that of Elsewhere, whose path is shorter.
func TestSQLCallbackBodyKeepsTheFramesOfTheCallsThatHandedItOn(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/app.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

type scope struct{ tx *sql.Tx }

func Transact(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	return transactRaw(ctx, db, fn)
}

func transactRaw(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	return runWrite(&scope{tx: tx}, fn)
}

func runWrite(sc *scope, fn func(*sql.Tx) error) error { return fn(sc.tx) }

func Elsewhere(ctx context.Context, st *store.Store) error {
	return Transact(ctx, st.DB(), func(tx *sql.Tx) error { return nil })
}

type App struct{ conn *sql.DB }

func pass(db *sql.DB) *sql.DB { return db }

func NewApp(st *store.Store) *App { return &App{conn: pass(pass(pass(st.DB())))} }

func (a *App) db() *sql.DB { return a.conn }

func (a *App) Save(ctx context.Context) error {
	return Transact(ctx, a.db(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from widgets where id = 97")
		return err
	})
}
`}))
	v := storeOfRow(t, w.sql(), `tx.ExecContext(ctx, "delete from widgets where id = 97")`)
	if v.Store != "store" {
		t.Fatalf("store: %+v", v)
	}
	if !strings.Contains(v.How, "app/app.go:39") || strings.Contains(v.How, "app/app.go:27") {
		t.Errorf("the path goes through Save's call of Transact (app.go:39), not Elsewhere's (app.go:27): %s", v.How)
	}
}

// The session database's socket: the proxy's listen serves it, and the launcher's connect with the
// URL ompsessions.Endpoint composes calls it. The write that hands Oh My Pi its URL is no call:
// Oh My Pi, outside the checkout, makes the call, so its end has no site
// here, and the row is the socket's serve end with Oh My Pi as its other end. The Cloud SQL
// connector's dial names no server (the instance is a run-time value), so its other end is open;
// its store is the session database whose socket the code that makes the dial serves. A connect
// with another URL is no such row.
func TestSQLSessionSocketAndCloudSQLDialAreRows(t *testing.T) {
	w := sqlModuleFiles(t, "github.com/sjawhar/legion/daemon",
		"\nrequire cloud.google.com/go/cloudsqlconn v0.0.0\n\nreplace cloud.google.com/go/cloudsqlconn => ./fakecloudsql\n", map[string]string{
			"fakecloudsql/go.mod": "module cloud.google.com/go/cloudsqlconn\n\ngo 1.27.3\n",
			"fakecloudsql/dialer.go": `package cloudsqlconn

import (
	"context"
	"net"
)

type Dialer struct{}

type DialOption func()

func (d *Dialer) Dial(ctx context.Context, instance string, opts ...DialOption) (net.Conn, error) {
	return nil, nil
}
`,
			"internal/ompsessions/endpoint.go": `package ompsessions

import (
	"context"
	"path/filepath"
)

const SocketName = ".s.PGSQL.5432"

type Endpoint struct{ SocketDir, Database, User string }

func (e Endpoint) Socket() string { return filepath.Join(e.SocketDir, SocketName) }

func (e Endpoint) ClientURL() string { return "postgres:///" + e.Database + "?host=" + e.SocketDir }

func (e Endpoint) AgentURL() string { return "postgres://" + e.User + "@localhost/" + e.Database + "?path=" + e.Socket() }

type Conn struct{}

func ConnectURL(ctx context.Context, dsn string) (*Conn, error) { return &Conn{}, nil }
`,
			"internal/sessionproxy/proxy.go": `package sessionproxy

import (
	"context"
	"net"

	"cloud.google.com/go/cloudsqlconn"
)

type Config struct{ Socket, Instance string }

type dialer struct{ d *cloudsqlconn.Dialer }

func (c dialer) Dial(ctx context.Context, instance string) (net.Conn, error) {
	return c.d.Dial(ctx, instance)
}

func Start(ctx context.Context, cfg Config) (net.Listener, error) {
	l, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		return nil, err
	}
	_, _ = Dialer(dialer{}).Dial(ctx, cfg.Instance)
	return l, nil
}

type Dialer interface {
	Dial(ctx context.Context, instance string) (net.Conn, error)
}
`,
			"internal/launcher/launcher.go": `package launcher

import (
	"context"
	"os"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
)

type sessionDial struct{ clientURL string }

func newSessionDial(clientURL string) sessionDial { return sessionDial{clientURL: clientURL} }

func (d sessionDial) url() string { return d.clientURL }

func (d sessionDial) dial(ctx context.Context) (*ompsessions.Conn, error) {
	return ompsessions.ConnectURL(ctx, d.url())
}

func writeCredential(path, content string) error { return os.WriteFile(path, []byte(content), 0o600) }

func startSession(ctx context.Context, dir string) (string, error) {
	config := sessionproxy.Config{Instance: "p:r:i"}
	local := ompsessions.Endpoint{SocketDir: dir, Database: "sessions", User: "u"}
	if err := writeCredential(dir+"/dsn", local.AgentURL()); err != nil {
		return "", err
	}
	config.Socket = local.Socket()
	if _, err := sessionproxy.Start(ctx, config); err != nil {
		return "", err
	}
	return local.ClientURL(), nil
}

func Resume(ctx context.Context, dir string) error {
	clientURL, err := startSession(ctx, dir)
	if err != nil {
		return err
	}
	_, err = newSessionDial(clientURL).dial(ctx)
	return err
}

func Other(ctx context.Context) error {
	_, err := ompsessions.ConnectURL(ctx, "postgres://elsewhere")
	return err
}
`,
		})
	type got struct {
		file   string
		line   int
		role   string
		to     string
		caller string
	}
	var rows []got
	for _, r := range w.sql() {
		if r.Name != sqlSessionSocket && r.Name != "a connection to a Cloud SQL instance" {
			continue
		}
		to := ""
		switch end := r.To.(type) {
		case sqlThing:
			to = end.Thing
		case openEnd:
			to = end.Reason
			if strings.HasPrefix(to, "the instance the connector dials is parameter instance of") {
				to = "instance open"
			}
		}
		for _, v := range r.Via {
			if v.Store != "internal/ompsessions" {
				t.Errorf("%s:%d: store %q, want internal/ompsessions", r.From[0].File, r.From[0].Line, v.Store)
			}
			if to == sqlAgentThing && !strings.Contains(v.How, "Oh My Pi's end has no site in the checkout") || to == sqlAgentThing && !strings.Contains(v.How, "internal/launcher/launcher.go:26") {
				t.Errorf("Oh My Pi's row says its end has no site here and where the URL is handed over: %s", v.How)
			}
			rows = append(rows, got{r.From[0].File, r.From[0].Line, v.Role, to, r.From[0].Caller})
		}
	}
	server, clients := "the socket's server is the row that serves it", "the socket's clients are the rows that call it"
	want := []got{
		{"internal/launcher/launcher.go", 18, "call", server, ""},
		{"internal/sessionproxy/proxy.go", 15, "call", "instance open", ""},
		{"internal/sessionproxy/proxy.go", 19, "serve", sqlAgentThing, ""},
		{"internal/sessionproxy/proxy.go", 19, "serve", clients, ""},
	}
	slices.SortFunc(rows, func(a, b got) int {
		return cmp.Or(strings.Compare(a.file, b.file), cmp.Compare(a.line, b.line), strings.Compare(a.to, b.to))
	})
	if !slices.Equal(rows, want) {
		t.Errorf("rows:\n%v\nwant:\n%v", rows, want)
	}
}

// transactRaw joins a transaction already open in the context (the daemon's pg.TransactRaw →
// join → inSavepoint): that transaction's tx is read back from the context, so its trace follows
// every store of the field and then any caller (Elsewhere's, the shortest). The path through the
// fresh transaction kept its values, and the row's how names it, not Elsewhere's call.
func TestSQLStorePathPrefersTheTraceThatKeptTheValueOverAFieldReadBackFromAContext(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/app.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

type scope struct{ tx *sql.Tx }

type key struct{}

func scopeOf(ctx context.Context) *scope { s, _ := ctx.Value(key{}).(*scope); return s }

func Transact(ctx context.Context, db *sql.DB, fn func(context.Context, *sql.Tx) error) error {
	return transactRaw(ctx, db, fn)
}

func transactRaw(ctx context.Context, db *sql.DB, fn func(context.Context, *sql.Tx) error) error {
	if open := scopeOf(ctx); open != nil {
		return fn(ctx, open.tx)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	sc := &scope{tx: tx}
	return runWrite(context.WithValue(ctx, key{}, sc), sc, fn)
}

func runWrite(ctx context.Context, sc *scope, fn func(context.Context, *sql.Tx) error) error {
	return fn(ctx, sc.tx)
}

func Elsewhere(ctx context.Context, st *store.Store) error {
	return Transact(ctx, st.DB(), func(ctx context.Context, tx *sql.Tx) error { return nil })
}

type App struct{ conn *sql.DB }

func pass(db *sql.DB) *sql.DB { return db }

func NewApp(st *store.Store) *App { return &App{conn: pass(pass(pass(st.DB())))} }

func (a *App) db() *sql.DB { return a.conn }

func (a *App) Save(ctx context.Context) error {
	return Transact(ctx, a.db(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from widgets where id = 96")
		return err
	})
}
`}))
	v := storeOfRow(t, w.sql(), `tx.ExecContext(ctx, "delete from widgets where id = 96")`)
	if v.Store != "store" {
		t.Fatalf("store: %+v", v)
	}
	if strings.Contains(v.How, "app/app.go:37") || !strings.Contains(v.How, "field tx of *app.scope of the value made at app/app.go:28") {
		t.Errorf("the path goes through the fresh transaction's scope (app.go:28), not Elsewhere's call (app.go:37): %s", v.How)
	}
}

// Two callers pass statements that read the same table through different parse-tree paths. The
// path kept must not depend on which caller is visited first: a closure's dynamic call sites come
// in no fixed order, and pgmigrate's (*watch).run$3 row changed between two runs.
func TestSQLCallerUsesMergeTheSameWhateverTheCallerOrder(t *testing.T) {
	a := []tableUse{{name: "pg_locks", role: "read", how: "PostgreSQL parse tree: SelectStmt.from_clause > JoinExpr.larg"}}
	b := []tableUse{{name: "pg_locks", role: "read", how: "PostgreSQL parse tree: SelectStmt.from_clause"}, {name: "t", role: "write", how: "PostgreSQL parse tree: InsertStmt.relation"}}
	ab := sqlAddUses(sqlAddUses(nil, a), b)
	ba := sqlAddUses(sqlAddUses(nil, b), a)
	same := len(ab) == len(ba)
	for i := 0; same && i < len(ab); i++ {
		same = ab[i].name == ba[i].name && ab[i].role == ba[i].role && ab[i].how == ba[i].how
	}
	if !same || len(ab) != 2 || ab[0].how != b[0].how {
		t.Errorf("a then b: %v\nb then a: %v\nwant both to keep %q", ab, ba, b[0].how)
	}
}

// A parameter that a closure captures is spilled into a cell at the function's entry, a store with
// no source line: the how names the parameter, not "local tx assigned at ?".
func TestSQLCapturedParameterIsNotALocalAssignedAtNoLine(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/app.go": `package app

import (
	"database/sql"

	"example.org/fixture/store"
)

func bound(tx *sql.Tx) func() {
	return func() { tx.Exec("delete from widgets where id = 97") }
}

func Run(st *store.Store) {
	tx, _ := st.DB().Begin()
	bound(tx)()
}
`}))
	v := storeOfRow(t, w.sql(), `tx.Exec("delete from widgets where id = 97")`)
	if v.Store != "store" || strings.Contains(v.How, "assigned at ?") || !strings.Contains(v.How, "parameter tx of") {
		t.Errorf("want store and the parameter tx, with no step without a line: %+v", v)
	}
}

func sqlTwoStores(extra map[string]string) map[string]string {
	files := storeWith(map[string]string{
		"shared/shared.go": `package shared

import "database/sql"

func Check(db *sql.DB) { db.QueryRow("select count(*) from pg_class") }

func Run(db *sql.DB, q string) { db.Exec(q) }

func Count(db *sql.DB) { db.QueryRow("select count(*) from doohickeys") }
`,
		"other/other.go": `package other

import (
	"database/sql"

	"example.org/fixture/shared"
)

type DB struct{ db *sql.DB }

func (d DB) Init() { d.db.Exec("create table if not exists doohickeys (id int)") }

func (d DB) B() {
	shared.Check(d.db)
	shared.Run(d.db, "delete from doohickeys where id = 99")
	shared.Count(d.db)
}
`,
		"app/app.go": `package app

import (
	"example.org/fixture/shared"
	"example.org/fixture/store"
)

func A(st *store.Store) {
	shared.Check(st.DB())
	shared.Run(st.DB(), "delete from widgets where id = 98")
	shared.Count(st.DB())
}
`,
	})
	for k, v := range extra {
		files[k] = v
	}
	return files
}

// A shared function that two callers hand their own databases runs on each database only in the
// programs that run its caller: the row splits by store, each end names in store_from the
// functions that hand it that store, and a statement the callers pass is a row at each caller's
// call, with that caller's database only.
// The rows a call gives stay apart when the document's rows are sorted and repeats dropped, and a
// store's row keeps only the tables that store's migrations create.
func TestSQLSharedCodeRowsSplitByStoreWithTheCallersThatHandThemTheirDatabase(t *testing.T) {
	w := fixtureFiles(t, sqlTwoStores(nil))
	type got struct{ store, from, uses string }
	var rows []got
	for _, r := range sortRows(w.sql()) {
		if r.From[0].File != "shared/shared.go" && !strings.HasPrefix(r.From[0].Expr, "shared.Run(") {
			continue
		}
		from := ""
		if r.From[0].StoreFrom != nil {
			from = strings.Join(*r.From[0].StoreFrom, ",")
		}
		var stores []string
		for _, v := range r.Via {
			stores = append(stores, v.Store)
		}
		rows = append(rows, got{strings.Join(slices.Compact(stores), ","), from, r.From[0].Expr + " " + strings.Join(uses(r), ",")})
	}
	slices.SortFunc(rows, func(a, b got) int { return cmp.Or(strings.Compare(a.uses, b.uses), strings.Compare(a.store, b.store)) })
	want := []got{
		{"store", "example.org/fixture/app.A", `db.QueryRow("select count(*) from doohickeys") call `},
		{"other", "(example.org/fixture/other.DB).B", `db.QueryRow("select count(*) from doohickeys") read doohickeys`},
		{"other", "(example.org/fixture/other.DB).B", `db.QueryRow("select count(*) from pg_class") call `},
		{"store", "example.org/fixture/app.A", `db.QueryRow("select count(*) from pg_class") call `},
		{"other", "", `shared.Run(d.db, "delete from doohickeys where id = 99") write doohickeys`},
		{"store", "", `shared.Run(st.DB(), "delete from widgets where id = 98") write widgets`},
	}
	if !slices.Equal(rows, want) {
		t.Errorf("rows:\n%v\nwant:\n%v", rows, want)
	}
}

// A handle that is also stored in a field of a store's type is that store's handle: the session
// package checks a transaction, then wraps the same transaction as pinned{tx}, the type its own
// CREATE TABLE runs through. The trace back from the transaction reaches another store.
func TestSQLHandleStoredInAStoreTypeIsThatStoresHandle(t *testing.T) {
	w := fixtureFiles(t, sqlTwoStores(map[string]string{
		"sess/sess.go": `package sess

import "database/sql"

type pinned struct{ tx *sql.Tx }

func (p pinned) init() { p.tx.Exec("create table if not exists notes (id int)") }

func Open(db *sql.DB) {
	tx, _ := db.Begin()
	tx.QueryRow("select setting from pg_settings where name = 'x'")
	pinned{tx}.init()
}
`,
		"app/open.go": `package app

import (
	"example.org/fixture/sess"
	"example.org/fixture/store"
)

func OpenSessions(st *store.Store) { sess.Open(st.DB()) }
`,
	}))
	var stores []string
	for _, r := range w.sql() {
		if strings.Contains(r.From[0].Expr, "pg_settings") {
			for _, v := range r.Via {
				stores = append(stores, v.Store+": "+v.How)
			}
		}
	}
	if len(stores) != 1 || !strings.HasPrefix(stores[0], "sess: ") || !strings.Contains(stores[0], "stored in field tx of") {
		t.Errorf("stores: %q, want the one of sess, through pinned{tx}", stores)
	}
}

// A statement passed into a shared helper (ompsessions' pinned.exec) is a row at the call that
// passes it, in the caller's function, so it is placed where the caller runs, not in every program
// that reaches the helper (the evidence table's CREATE and INSERT run only in the
// worker shim, not in the launcher that also reaches the helper). The helper's call stays in the
// how, and each row names only the tables its own caller passes.
func TestSQLStatementPassedIntoAHelperIsARowAtTheCallThatPassesIt(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"sessions/sessions.go": `package sessions

import (
	"context"
	"database/sql"
)

type Conn struct{ c *sql.DB }

type pinned struct{ tx *sql.Tx }

func (p pinned) exec(ctx context.Context, statement string) error {
	_, err := p.tx.ExecContext(ctx, statement)
	return err
}

func inTransaction(ctx context.Context, conn *Conn, fn func(pinned) error) error {
	tx, err := conn.c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	return fn(pinned{tx: tx})
}

func Save(ctx context.Context, conn *Conn) error {
	return inTransaction(ctx, conn, func(p pinned) error {
		if err := p.exec(ctx, "create table if not exists files (path text)"); err != nil {
			return err
		}
		return p.exec(ctx, "insert into files (path) values ('a')")
	})
}

type Evidence struct{}

func (e *Evidence) insert(ctx context.Context, p pinned) error {
	return p.exec(ctx, "insert into evidence (kind) values ('x')")
}

func OpenEvidence(ctx context.Context, conn *Conn) error {
	e := &Evidence{}
	return inTransaction(ctx, conn, func(p pinned) error {
		if err := p.exec(ctx, "create table if not exists evidence (kind text)"); err != nil {
			return err
		}
		return e.insert(ctx, p)
	})
}
`}))
	rows := w.sql()
	for _, r := range rows {
		if r.From[0].Expr == `p.tx.ExecContext(ctx, statement)` {
			t.Errorf("the helper's own call is still a row: %v", uses(r))
		}
	}
	want := map[string][2]string{
		`p.exec(ctx, "insert into evidence (kind) values ('x')")`:        {"(*example.org/fixture/sessions.Evidence).insert", "write evidence"},
		`p.exec(ctx, "create table if not exists evidence (kind text)")`: {"example.org/fixture/sessions.OpenEvidence$1", "create evidence"},
		`p.exec(ctx, "create table if not exists files (path text)")`:    {"example.org/fixture/sessions.Save$1", "create files"},
		`p.exec(ctx, "insert into files (path) values ('a')")`:           {"example.org/fixture/sessions.Save$1", "write files"},
	}
	for expr, w := range want {
		r := rowAt(t, rows, expr)
		got := [2]string{r.From[0].Symbol, strings.Join(uses(r), ",")}
		if got != w {
			t.Errorf("%s: got %q, want %q", expr, got, w)
		}
		if len(r.Via) != 1 || r.Via[0].Store != "sessions" || !strings.Contains(r.Via[0].How, "and exec runs it at sessions/sessions.go:13") {
			t.Errorf("%s: want the store sessions and the helper's call in the how: %+v", expr, r.Via)
		}
		if !strings.Contains(expr, r.Name) {
			t.Errorf("%s: the row's name is %q, not the statement the call passes", expr, r.Name)
		}
	}
}

// A caller that passes on a statement parameter of its own (ompsessions' firstNaming, which
// FindByID hands byIDTable and byName) is a helper too: the row is at the call that passes the
// constant statement, with both helpers in the how, and the inner helper's call of the outer one
// is no row of its own.
func TestSQLStatementPassedThroughTwoHelpersIsARowAtTheFirstCall(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"sessions/sessions.go": `package sessions

import (
	"context"
	"database/sql"
)

type Conn struct{ c *sql.DB }

type pinned struct{ tx *sql.Tx }

func (p pinned) query(ctx context.Context, statement string) error {
	_, err := p.tx.QueryContext(ctx, statement)
	return err
}

func inTransaction(ctx context.Context, conn *Conn, fn func(pinned) error) error {
	tx, err := conn.c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	return fn(pinned{tx: tx})
}

func firstNaming(ctx context.Context, p pinned, statement string) error {
	return p.query(ctx, statement)
}

const byID = "select path from ids"

const byName = "select path from files"

func Find(ctx context.Context, conn *Conn) error {
	return inTransaction(ctx, conn, func(p pinned) error {
		if err := firstNaming(ctx, p, byID); err != nil {
			return err
		}
		return firstNaming(ctx, p, byName)
	})
}

func Setup(ctx context.Context, conn *Conn) error {
	return inTransaction(ctx, conn, func(p pinned) error {
		if err := p.query(ctx, "create table if not exists ids (path text)"); err != nil {
			return err
		}
		return p.query(ctx, "create table if not exists files (path text)")
	})
}
`}))
	rows := w.sql()
	for _, r := range rows {
		if r.From[0].Expr == `p.query(ctx, statement)` || r.From[0].Expr == `p.tx.QueryContext(ctx, statement)` {
			t.Errorf("a helper's own call is still a row: %s %v", r.From[0].Expr, uses(r))
		}
	}
	want := map[string]string{
		`firstNaming(ctx, p, byID)`:   "read ids",
		`firstNaming(ctx, p, byName)`: "read files",
	}
	for expr, use := range want {
		r := rowAt(t, rows, expr)
		if got := strings.Join(uses(r), ","); got != use || r.From[0].Symbol != "example.org/fixture/sessions.Find$1" {
			t.Errorf("%s: got %q in %s, want %q in Find$1", expr, got, r.From[0].Symbol, use)
		}
		if len(r.Via) != 1 || r.Via[0].Store != "sessions" ||
			!strings.Contains(r.Via[0].How, "as its parameter statement, and firstNaming passes it on at sessions/sessions.go:26") ||
			!strings.Contains(r.Via[0].How, "and query runs it at sessions/sessions.go:13") {
			t.Errorf("%s: want the store sessions and both helpers' calls in the how: %+v", expr, r.Via)
		}
	}
}
