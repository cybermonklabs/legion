package main

import (
	"slices"
	"strings"
	"testing"
)

func TestSQLRuntimeStatementOverConstantList(t *testing.T) {
	w := fixture(t, "", `
import "database/sql"
type write struct{ sql string }
func each(db *sql.DB, names []string) {
	for _, table := range []string{"parked", "readmitted"} {
		db.Exec("update "+table+" set claimed = $1", 1)
	}
	for _, statement := range []string{"delete from claims", "delete from holds"} {
		db.Exec(statement)
	}
	for _, w := range []write{{sql: "insert into audit select * from events"}, {sql: "truncate staging"}} {
		db.Exec(w.sql)
	}
	for _, statement := range append([]string{"delete from fixed"}, names...) {
		db.Exec(statement)
	}
}
`)
	rows := w.sql()
	want := map[string][]string{
		`db.Exec("update "+table+" set claimed = $1", 1)`: {"write parked", "write readmitted"},
		`db.Exec(statement)`:                              nil,
		`db.Exec(w.sql)`:                                  {"read events", "write audit", "write staging"},
	}
	for expr, roles := range want {
		if roles == nil {
			continue
		}
		if got := uses(rowAt(t, rows, expr)); !slices.Equal(got, roles) {
			t.Errorf("%s: via %v, want %v (%+v)", expr, got, roles, rowAt(t, rows, expr).Via)
		}
	}
	var lists [][]string
	for _, r := range rows {
		if r.From[0].Expr == `db.Exec(statement)` {
			lists = append(lists, uses(r))
		}
	}
	slices.SortFunc(lists, func(a, b []string) int { return strings.Compare(strings.Join(a, ","), strings.Join(b, ",")) })
	if len(lists) != 2 || !slices.Equal(lists[0], []string{"write claims", "write holds"}) || !slices.Equal(lists[1], []string{"write fixed"}) {
		t.Errorf("loops over constant statements: %v", lists)
	}
}

func TestSQLRuntimeStatementThroughWrapperCallers(t *testing.T) {
	w := fixtureModule(t, "github.com/sjawhar/envoy/fixture", `require github.com/jackc/pgx/v5 v5.13.0`, `
import ("context"; "github.com/jackc/pgx/v5"; "github.com/jackc/pgx/v5/pgconn")
type pinned struct{ tx pgx.Tx }
func (p pinned) exec(ctx context.Context, sql string) (pgconn.CommandTag, error) { return p.tx.Exec(ctx, sql) }
type Harness struct{ conn *pgx.Conn }
func (h *Harness) Exec(statement string) pgconn.CommandTag { tag, _ := h.conn.Exec(context.Background(), statement); return tag }
func send(ctx context.Context, p pinned, h *Harness) {
	p.exec(ctx, "insert into omp_files (path) values ($1)")
	p.exec(ctx, "select content from omp_parts")
	h.Exec("delete from issue_links")
}
`)
	rows := w.sql()
	for expr, want := range map[string]string{
		`p.exec(ctx, "insert into omp_files (path) values ($1)")`: "write omp_files",
		`p.exec(ctx, "select content from omp_parts")`:            "read omp_parts",
	} {
		if got := uses(rowAt(t, rows, expr)); !slices.Equal(got, []string{want}) {
			t.Errorf("a wrapper's statement parameter is a row at each caller's call: %s: %v, want %s", expr, got, want)
		}
	}
	harness := rowAt(t, rows, `h.conn.Exec(context.Background(), statement)`)
	if len(harness.Via) != 1 || !strings.Contains(harness.Via[0].Open, "row of its own") {
		t.Errorf("a wrapper whose callers are rows should not repeat them: %+v", harness.Via)
	}
}

func TestSQLStoreFollowsVariableAssignedInClosure(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/begin_closure.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

func Settle(ctx context.Context, st *store.Store) {
	var tx *sql.Tx
	begin := func() {
		next, _ := st.DB().BeginTx(ctx, nil)
		tx = next
	}
	begin()
	tx.ExecContext(ctx, "update widgets set id = 11")
}
`}))
	if v := storeOfRow(t, w.sql(), `tx.ExecContext(ctx, "update widgets set id = 11")`); v.Store != "store" {
		t.Errorf("a variable a closure assigns should take the closure's value: %+v", v)
	}
}

func TestSQLRuntimeStatementReadFromStructField(t *testing.T) {
	w := fixture(t, "", `
import "database/sql"
type reads struct{ insert, again string }
var keyword = reads{insert: "insert into keyword_versions select * from staged", again: "update keyword_versions set n = 1"}
func write(db *sql.DB, r reads, repeat bool) {
	query := r.insert
	if repeat {
		query = r.again
	}
	db.Exec(query)
}
func Run(db *sql.DB) { write(db, keyword, false) }
`)
	if got := uses(rowAt(t, w.sql(), `db.Exec(query)`)); !slices.Equal(got, []string{"read staged", "write keyword_versions"}) {
		t.Errorf("a statement read from a struct field should take the texts stored there: %v", got)
	}
}

func TestSQLRuntimeStatementOverPackageList(t *testing.T) {
	w := fixture(t, "", `
import "database/sql"
var createTables = []string{"create table if not exists public.files (path text)", "create table if not exists public.parts (path text)"}
var names = [...]string{"files", "parts"}
func Ensure(db *sql.DB, present []bool) {
	for i, statement := range createTables {
		if !present[i] {
			db.Exec(statement)
		}
	}
	for i := range names {
		db.Exec("truncate public." + names[i])
	}
}
`)
	rows := w.sql()
	if got := uses(rowAt(t, rows, `db.Exec(statement)`)); !slices.Equal(got, []string{"create files", "create parts"}) {
		t.Errorf("a loop over a package list should take each element: %v %+v", got, rowAt(t, rows, `db.Exec(statement)`).Via)
	}
	if got := uses(rowAt(t, rows, `db.Exec("truncate public." + names[i])`)); !slices.Equal(got, []string{"write files", "write parts"}) {
		t.Errorf("an index into a package array should take each element: %v", got)
	}
}

func TestSQLRuntimeStatementFromOneOfSeveralResults(t *testing.T) {
	w := fixture(t, "", `
import ("database/sql"; "errors")
func build(columns string, markdown string) (string, []any, error) {
	if markdown == "" {
		return "", nil, errors.New("empty")
	}
	return "insert into versions (" + columns + ") select " + columns + " from drafts", []any{markdown}, nil
}
func load(db *sql.DB, columns, markdown string) error {
	statement, args, err := build(columns, markdown)
	if err != nil {
		return err
	}
	_, err = db.Exec(statement, args...)
	return err
}
`)
	if got := uses(rowAt(t, w.sql(), `db.Exec(statement, args...)`)); !slices.Equal(got, []string{"read drafts", "write versions"}) {
		t.Errorf("a statement that is one result of a call should take the callee's returns: %v", got)
	}
}

// A name the statement's own WITH defines is never a table. Dispatch's attribution query
// (delivery/attribution.go:495) is a chain of more than 24 concatenated parts; SSA nests the chain
// to the left, so the part that defines the CTE candidates lies deep in the chain,
// and the read of candidates at :527 is still no table.
func TestSQLLongConcatenationKeepsItsCTE(t *testing.T) {
	var chain strings.Builder
	chain.WriteString(`"cands as (select id from widgets where id = " + x + "), "`)
	for range 30 {
		chain.WriteString(` + step()`)
	}
	chain.WriteString(` + "j as (select id from cands)"`)
	w := fixture(t, "", `
import "database/sql"
func step() string { return "k as (select 1), " }
func terms(x string) string { return `+chain.String()+` }
func query(x string) string { return "with " + terms(x) + " select * from j, gadgets" }
func run(db *sql.DB, limit string) { db.Query(query(limit)) }
`)
	r := rowAt(t, w.sql(), `db.Query(query(limit))`)
	if got := uses(r); !slices.Equal(got, []string{"read gadgets", "read widgets"}) {
		t.Errorf("a long concatenation should keep the WITH that defines cands: via %v (%+v)", got, r.Via)
	}
}
