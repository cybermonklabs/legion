package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func storeWith(extra map[string]string) map[string]string {
	files := maps.Clone(storeFixture)
	files["store/access.go"] = `package store

import "database/sql"

type Pool struct{ db *sql.DB }

func (s *Store) DB() *sql.DB { return s.db }
func (s *Store) DSN() string { return s.dsn }
func (s *Store) Wrap() *Pool { return &Pool{db: s.db} }
`
	files["store/store.go"] = strings.Replace(files["store/store.go"], "type Store struct{ db *sql.DB }", "type Store struct {\n\tdb   *sql.DB\n\tdsn  string\n\tpool *Pool\n}", 1)
	maps.Copy(files, extra)
	return files
}

func storeOfRow(t *testing.T, rows []row, expr string) via {
	t.Helper()
	r := rowAt(t, rows, expr)
	if len(r.Via) == 0 {
		t.Fatalf("%s: no via", expr)
	}
	return r.Via[0]
}

func TestSQLStoreFollowsInterfaceMethodCalls(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/iface.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

type Recorder interface {
	Save(ctx context.Context, tx *sql.Tx) error
}

type pgRecorder struct{}

func (pgRecorder) Save(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "insert into widgets (id) values (2)")
	return err
}

func NewRecorder() Recorder { return pgRecorder{} }

func Use(ctx context.Context, st *store.Store, r Recorder) error {
	return st.InTx(ctx, func(tx *sql.Tx) error { return r.Save(ctx, tx) })
}
`}))
	if v := storeOfRow(t, w.sql(), `tx.ExecContext(ctx, "insert into widgets (id) values (2)")`); v.Store != "store" {
		t.Errorf("a method called through an interface should take its callers' handle: %+v", v)
	}
}

func TestSQLStoreFollowsClosureStoredInField(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/field.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

type attempt struct {
	fail func(ctx context.Context, tx *sql.Tx) error
}

func makeAttempt() attempt {
	return attempt{fail: func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from gadgets")
		return err
	}}
}

func Fail(ctx context.Context, st *store.Store) error {
	a := makeAttempt()
	return st.InTx(ctx, func(tx *sql.Tx) error { return a.fail(ctx, tx) })
}
`}))
	if v := storeOfRow(t, w.sql(), `tx.ExecContext(ctx, "delete from gadgets")`); v.Store != "store" {
		t.Errorf("a closure stored in a field should take the handle its field's callers pass: %+v", v)
	}
}

func TestSQLStoreFollowsHandleThatOnlyBeginsTransactions(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/begin.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

type beginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

func transact(ctx context.Context, pool beginner) {
	tx, _ := pool.BeginTx(ctx, nil)
	tx.ExecContext(ctx, "update gadgets set id = 3")
}

func Run(ctx context.Context, st *store.Store) { transact(ctx, st.DB()) }
`}))
	if v := storeOfRow(t, w.sql(), `tx.ExecContext(ctx, "update gadgets set id = 3")`); v.Store != "store" {
		t.Errorf("an interface whose method begins a transaction is a handle: %+v", v)
	}
}

func TestSQLStoreFollowsCapturedVariable(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/captured.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

func Captured(ctx context.Context, st *store.Store) {
	var db *sql.DB
	run := func() { db.ExecContext(ctx, "delete from widgets where id = 9") }
	db = st.DB()
	run()
}
`}))
	if v := storeOfRow(t, w.sql(), `db.ExecContext(ctx, "delete from widgets where id = 9")`); v.Store != "store" {
		t.Errorf("a variable the closure captures should take what the enclosing function stores in it: %+v", v)
	}
}

func TestSQLStoreIgnoresNilPathWhenNaming(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/maybe.go": `package app

import (
	"context"
	"database/sql"
)

func Maybe(ctx context.Context, given *sql.DB, use bool) {
	var db *sql.DB
	if use {
		db = given
	}
	db.ExecContext(ctx, "select id from widgets where id = 7")
}
`}))
	v := storeOfRow(t, w.sql(), `db.ExecContext(ctx, "select id from widgets where id = 7")`)
	if v.Store != "" || !strings.Contains(v.Open, "no static caller") {
		t.Errorf("the open reason should name the path a handle could come from, not the nil one: %+v", v)
	}
}

func TestSQLStoreFollowsOpenerOperandsToTheStore(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/registry.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

func Registry(ctx context.Context, st *store.Store) {
	db, _ := sql.Open("pgx", st.DSN())
	db.ExecContext(ctx, "insert into gadgets (id) values (5)")
}
`}))
	v := storeOfRow(t, w.sql(), `db.ExecContext(ctx, "insert into gadgets (id) values (5)")`)
	if v.Store != "store" || !strings.Contains(v.How, "database/sql.Open") {
		t.Errorf("a pool opened from the store's own DSN reaches the store: %+v", v)
	}
}

func TestSQLStoreAnchorsHandleFieldOfAnchor(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/pool.go": `package app

import (
	"context"

	"example.org/fixture/store"
)

func UsePool(ctx context.Context, p *store.Pool) { p.Exec(ctx, "delete from gadgets where id = 4") }
`, "store/pool_exec.go": `package store

import (
	"context"
	"database/sql"
)

func (p *Pool) Exec(ctx context.Context, statement string) (sql.Result, error) {
	return p.db.ExecContext(ctx, statement)
}
`}))
	if v := storeOfRow(t, w.sql(), `p.Exec(ctx, "delete from gadgets where id = 4")`); v.Store != "store" {
		t.Errorf("a handle-typed field of an anchor (Store.pool *Pool) reaches the same store: %+v", v)
	}
}

func TestSQLMigrationSetsKeepTheirCallingContext(t *testing.T) {
	runner := `package runner

import (
	"context"
	"database/sql"
	"io/fs"
)

func Load(files fs.FS) []string {
	names, _ := fs.Glob(files, "*/*.up.sql")
	var out []string
	for _, name := range names {
		text, _ := fs.ReadFile(files, name)
		out = append(out, string(text))
	}
	return out
}

func Apply(ctx context.Context, db *sql.DB, statements []string) {
	for _, s := range statements {
		db.ExecContext(ctx, s)
	}
}
`
	store := func(pkg, table string) map[string]string {
		return map[string]string{
			pkg + "/store.go": `package ` + pkg + `

import (
	"context"
	"database/sql"
	"embed"

	"example.org/fixture/runner"
)

//go:embed migrations/*.up.sql
var files embed.FS

type Store struct{ db *sql.DB }

func (s *Store) Migrate(ctx context.Context) {
	statements := runner.Load(files)
	runner.Apply(ctx, s.db, statements)
}
`,
			pkg + "/migrations/1_" + table + ".up.sql": "create table " + table + " (id int);\n",
		}
	}
	files := map[string]string{"runner/runner.go": runner}
	maps.Copy(files, store("one", "first"))
	maps.Copy(files, store("two", "second"))
	w := fixtureFiles(t, files)
	var got []string
	for _, r := range w.sql() {
		for _, v := range r.Via {
			if v.Role == "create" {
				got = append(got, v.Name+" "+v.Store)
			}
		}
	}
	slices.Sort(got)
	if want := []string{"first one", "second two"}; !slices.Equal(got, want) {
		t.Errorf("each set's tables belong to the store that applies it: %v, want %v", got, want)
	}
}

func TestSQLStoreFollowsBatchToItsSend(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.org/fixture\n\ngo 1.27.3\n\nrequire github.com/jackc/pgx/v5 v5.13.0\n",
		"store/store.go": `package store

import (
	"context"
	"embed"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.up.sql
var migrationFiles embed.FS

type Store struct{ pool *pgxpool.Pool }

func (s *Store) Migrate(ctx context.Context) error {
	names, _ := fs.Glob(migrationFiles, "migrations/*.up.sql")
	for _, name := range names {
		text, _ := fs.ReadFile(migrationFiles, name)
		if _, err := s.pool.Exec(ctx, string(text)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Pool() *pgxpool.Pool { return s.pool }
`,
		"store/migrations/1_widgets.up.sql": "create table widgets (id int);\n",
		"app/app.go": `package app

import (
	"context"

	"github.com/jackc/pgx/v5"

	"example.org/fixture/store"
)

func Send(ctx context.Context, st *store.Store) error {
	b := &pgx.Batch{}
	b.Queue("insert into widgets (id) values (1)")
	return st.Pool().SendBatch(ctx, b).Close()
}
`,
	}
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tidy := exec.Command("go", "mod", "tidy")
	tidy.Dir = dir
	tidy.Env = append(os.Environ(), "GOWORK=off")
	if log, err := tidy.CombinedOutput(); err != nil {
		t.Fatalf("resolve fixture dependencies: %v\n%s", err, log)
	}
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	if v := storeOfRow(t, w.sql(), `st.Pool().SendBatch(ctx, b)`); v.Store != "store" {
		t.Errorf("a batch takes the store of the handle that sends it: %+v", v)
	}
}

func TestSQLStoreIgnoresEmbeddedDataThatIsNotPostgreSQL(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{
		"docs/blocks.json": `{"blocks": ["paragraph", "heading"]}` + "\n",
		"docs/docs.go": `package docs

import (
	"context"
	"database/sql"
	_ "embed"

	"example.org/fixture/store"
)

//go:embed blocks.json
var blocks string

type Service struct{ db *sql.DB }

func New(st *store.Store) *Service { return &Service{db: st.DB()} }

func (s *Service) Index(ctx context.Context) {
	s.db.ExecContext(ctx, "insert into widgets (id) select length('"+blocks+"')")
}

func (s *Service) Clear(ctx context.Context) { s.db.ExecContext(ctx, "delete from widgets") }
`}))
	rows := w.sql()
	if v := storeOfRow(t, rows, `s.db.ExecContext(ctx, "delete from widgets")`); v.Store != "store" {
		t.Errorf("an embedded file PostgreSQL does not parse is not a migration set: %+v", v)
	}
}

func TestSQLStoreFollowsFunctionValues(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/values.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

type Options struct{ Agreed func(tx *sql.Tx) error }

func Cutover() func(tx *sql.Tx) error {
	return func(tx *sql.Tx) error { _, err := tx.Exec("update widgets set id = 21"); return err }
}

func Start(ctx context.Context, st *store.Store) error {
	opts := Options{Agreed: Cutover()}
	return st.InTx(ctx, func(tx *sql.Tx) error { return opts.Agreed(tx) })
}

func Rehold(ctx context.Context, st *store.Store) error {
	queue := func(tx *sql.Tx) error { _, err := tx.Exec("update widgets set id = 22"); return err }
	return st.InTx(ctx, func(tx *sql.Tx) error { return queue(tx) })
}
`}))
	rows := w.sql()
	for _, expr := range []string{`tx.Exec("update widgets set id = 21")`, `tx.Exec("update widgets set id = 22")`} {
		if v := storeOfRow(t, rows, expr); v.Store != "store" {
			t.Errorf("%s: a function value's caller should give its parameter: %+v", expr, v)
		}
	}
}

func TestSQLStoreNamesPackageThatCreatesItsTablesAtRunTime(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{
		"sessions/sessions.go": `package sessions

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

func Connect(dsn string) (*Conn, error) {
	db, err := sql.Open("pgx", dsn)
	return &Conn{c: db}, err
}

func inTransaction(ctx context.Context, conn *Conn, fn func(pinned) error) error {
	tx, err := conn.c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	return fn(pinned{tx: tx})
}

var createTables = []string{"CREATE TABLE IF NOT EXISTS public.files (path text)"}

func CreateTables(ctx context.Context, conn *Conn) error {
	return inTransaction(ctx, conn, func(p pinned) error {
		for _, statement := range createTables {
			if err := p.exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	})
}

func Save(ctx context.Context, conn *Conn) error {
	return inTransaction(ctx, conn, func(p pinned) error { return p.exec(ctx, "insert into public.files (path) values ('a')") })
}
`,
		"app/extra.go": `package app

import (
	"context"

	"example.org/fixture/store"
)

func Extra(ctx context.Context, st *store.Store) { st.DB().ExecContext(ctx, "create table extra (id int)") }
`}))
	rows := w.sql()
	var got []string
	for _, expr := range []string{`p.exec(ctx, statement)`, `p.exec(ctx, "insert into public.files (path) values ('a')")`} {
		for _, v := range rowAt(t, rows, expr).Via {
			got = append(got, v.Role+" "+v.Name+" store="+v.Store)
		}
	}
	slices.Sort(got)
	if want := []string{"create files store=sessions", "write files store=sessions"}; !slices.Equal(got, want) {
		t.Errorf("a package creating its own tables at run time names their store:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if v := storeOfRow(t, rows, `st.DB().ExecContext(ctx, "create table extra (id int)")`); v.Store != "store" || v.Role != "create" {
		t.Errorf("a runtime CREATE TABLE on a migrated store keeps that store: %+v", v)
	}
}

func TestSQLStoreKeepsTheCallThatMadeALibraryValue(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{
		"pg/pg.go": `package pg

import "database/sql"

type Conn struct{ conn *sql.DB }

func Dial(db *sql.DB) *Conn { return &Conn{conn: db} }

func (c *Conn) Begin() *sql.Tx {
	tx, _ := c.conn.Begin()
	return tx
}
`,
		"app/listen.go": `package app

import (
	"database/sql"

	"example.org/fixture/pg"
	"example.org/fixture/store"
)

func Listen(st *store.Store) { pg.Dial(st.DB()).Begin().Exec("update widgets set id = 31") }

func Sessions(dsn string) {
	db, _ := sql.Open("pgx", dsn)
	conn := pg.Dial(db)
	conn.Begin().Exec("insert into session_files (path) values ('a')")
}
`}))
	rows := w.sql()
	if v := storeOfRow(t, rows, `conn.Begin().Exec("insert into session_files (path) values ('a')")`); v.Store != "" {
		t.Errorf("a library value made from a runtime DSN must not take the store of another caller of the library: %+v", v)
	}
	if v := storeOfRow(t, rows, `pg.Dial(st.DB()).Begin().Exec("update widgets set id = 31")`); v.Store != "store" {
		t.Errorf("a library value made from a store's handle keeps that store: %+v", v)
	}
}

func TestSQLStoreNamesPackageWhoseTablesNoReachedMigrationCreates(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{
		"sessions/sessions.go": `package sessions

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

type pinned struct{ tx *sql.Tx }

func (p pinned) exec(ctx context.Context, statement string) error {
	_, err := p.tx.ExecContext(ctx, statement)
	return err
}

func inTransaction(ctx context.Context, st *store.Store, fn func(pinned) error) error {
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	return fn(pinned{tx: tx})
}

func CreateTables(ctx context.Context, st *store.Store) error {
	return inTransaction(ctx, st, func(p pinned) error { return p.exec(ctx, "CREATE TABLE IF NOT EXISTS public.files (path text)") })
}

func Save(ctx context.Context, st *store.Store) error {
	return inTransaction(ctx, st, func(p pinned) error { return p.exec(ctx, "insert into widgets (id) values (41)") })
}
`}))
	rows := w.sql()
	var got []string
	for _, expr := range []string{`p.exec(ctx, "CREATE TABLE IF NOT EXISTS public.files (path text)")`, `p.exec(ctx, "insert into widgets (id) values (41)")`} {
		for _, v := range rowAt(t, rows, expr).Via {
			got = append(got, v.Role+" "+v.Name+" store="+v.Store)
		}
	}
	slices.Sort(got)
	if want := []string{"create files store=sessions", "write widgets store=sessions"}; !slices.Equal(got, want) {
		t.Errorf("a package creating tables no reached store's migrations create names their store:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
