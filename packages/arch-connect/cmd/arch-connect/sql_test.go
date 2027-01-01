package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSQLUsesResolvedStatementsAndPostgresTables(t *testing.T) {
	w := fixture(t, "", `
import "database/sql"
const relation = "audit.events"
var insert = "WITH picked AS (SELECT id FROM staging) INSERT INTO " + relation + " SELECT id FROM picked WHERE 'from phantom' <> ''"
func send(db *sql.DB, runtime string) {
 db.Exec(insert)
 db.Query(runtime)
}
`)
	rows := w.sql()
	if len(rows) != 2 {
		t.Fatalf("got %d SQL rows: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if _, ok := r.To.(openEnd); !ok {
			t.Fatalf("database receiver should be open: %+v", r)
		}
		switch r.From[0].Expr {
		case "db.Exec(insert)":
			if !strings.Contains(r.Name, "INSERT INTO audit.events") || !strings.Contains(r.Join.Detail, "audit.events, staging") || strings.Contains(r.Join.Detail, "picked") || strings.Contains(r.Join.Detail, "phantom") {
				t.Fatalf("wrong statement or tables: %+v", r)
			}
		case "db.Query(runtime)":
			encoded, err := json.Marshal(r)
			if err != nil || r.Name != "(runtime statement)" || !strings.Contains(string(encoded), `"call":"Query"`) {
				t.Fatalf("runtime query should keep the method separate from the statement: %s (%v)", encoded, err)
			}
			if !strings.Contains(r.To.(openEnd).Reason, "constant") {
				t.Fatalf("wrong dynamic-query explanation: %+v", r)
			}
		default:
			t.Fatalf("wrong crossing expression: %+v", r)
		}
	}
}

func TestSQLResolvesFixedGoBuilder(t *testing.T) {
	w := fixture(t, "", `
import ("database/sql"; "strings")
type parts struct { name string; wrapper func(string) string }
func keep(s string) string {return s}
func builder(prefix string, p parts) ([]string, string) {
	name := "runtime"
	if prefix != "" { name = p.wrapper(prefix + p.name) }
	return []string{"SELECT", "*", "FROM", name}, ""
}
var list, suffix = builder("audit.", parts{name:"events",wrapper:keep})
var statement = strings.Join(list, " ") + suffix
func send(db *sql.DB) { db.Exec(statement) }
`)
	rows := w.sql()
	if len(rows) != 1 || rows[0].Name != "SELECT * FROM audit.events" || !strings.Contains(rows[0].Join.Detail, "audit.events") {
		t.Fatalf("fixed Go builder did not resolve: %+v", rows)
	}
}

func TestSQLWrapperReadsStatementBeforeBindArguments(t *testing.T) {
	w := fixtureModule(t, "github.com/sjawhar/envoy/fixture", `require github.com/jackc/pgx/v5 v5.13.0`, `
import ("context"; "github.com/jackc/pgx/v5"; "github.com/jackc/pgx/v5/pgconn")
type Harness struct { conn *pgx.Conn }
func (h *Harness) Exec(statement string, args ...any) pgconn.CommandTag {
 tag, _ := h.conn.Exec(context.Background(), statement, args...)
 return tag
}
type Execer interface { Exec(context.Context, string, ...any) (pgconn.CommandTag, error) }
func send(h *Harness, db Execer, ctx context.Context, value string) {
 h.Exec("insert into issue_links values ($1)", value)
 db.Exec(ctx, "delete from other_links where id = $1", value)
 h.conn.Prepare(ctx, "lookup", "select id from credential_requests")
}
`)
	want := map[string]string{
		`h.Exec("insert into issue_links values ($1)", value)`:         "insert into issue_links values ($1)",
		`db.Exec(ctx, "delete from other_links where id = $1", value)`: "delete from other_links where id = $1",
	}
	prepare := `h.conn.Prepare(ctx, "lookup", "select id from credential_requests")`
	for _, r := range w.sql() {
		expr := r.From[0].Expr
		if expr == prepare {
			t.Errorf("a prepare runs no statement, so it is no row: %+v", r)
		}
		if name, ok := want[expr]; ok {
			if r.Name != name {
				t.Errorf("%s statement = %q, want %q", expr, r.Name, name)
			}
			delete(want, expr)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing SQL calls: %v", want)
	}
}

func TestSQLLockTargetsReferToExistingRelations(t *testing.T) {
	w := fixture(t, "", `
import "database/sql"
func lock(db *sql.DB) {
	db.Query("select c.id from auth.launcher_credentials c join credential_requests r on r.id = c.id for no key update of c, r")
	db.Query("select id from credential_requests for update of credential_requests")
}
`)
	rows := w.sql()
	if len(rows) != 2 {
		t.Fatalf("got %d SQL rows, want both locking queries", len(rows))
	}
	for _, r := range rows {
		want := "; tables: credential_requests"
		if strings.Contains(r.Name, "launcher_credentials") {
			want = "; tables: auth.launcher_credentials, credential_requests"
		}
		if !strings.HasSuffix(r.Join.Detail, want) {
			t.Errorf("got tables %q, want suffix %q", r.Join.Detail, want)
		}
	}
}

func TestSQLFixedFormatterAndDepth(t *testing.T) {
	w := fixture(t, "", `
import ("database/sql"; "fmt"; "strconv")
func selectFrom(schema, table string) string { return fmt.Sprintf("select * from %[2]s.%[1]s", table, schema) }
var depth = strconv.Itoa(7)
var fixed = selectFrom("auth", "events") + " where depth < " + depth
func send(db *sql.DB, runtime string) {
 db.Query(fixed)
 db.Query(selectFrom(runtime, "events"))
}
`)
	rows := w.sql()
	if len(rows) != 2 {
		t.Fatalf("got %d SQL rows, want two", len(rows))
	}
	for _, r := range rows {
		switch r.From[0].Expr {
		case "db.Query(fixed)":
			if r.Name != "select * from auth.events where depth < 7" || !strings.HasSuffix(r.Join.Detail, "tables: auth.events") {
				t.Errorf("constant formats and initializer did not resolve: %+v", r)
			}
		case `db.Query(selectFrom(runtime, "events"))`:
			if r.Name != "(runtime statement)" {
				t.Errorf("runtime argument yielded a fixed statement: %+v", r)
			}
		default:
			t.Errorf("unexpected query: %s", r.From[0].Expr)
		}
	}
}

func TestSQLRecognizesDaemonTypedStatement(t *testing.T) {
	w := fixtureModule(t, "github.com/sjawhar/legion/daemon/internal/platform/pg", `require github.com/jackc/pgx/v5 v5.13.0`, `
import ("context"; "github.com/jackc/pgx/v5/pgconn")
type Statement struct {sql string; args []any}
func Write(sql string, args ...any) Statement { return Statement{sql:sql, args:args} }
type Tx interface { Exec(context.Context, Statement) (pgconn.CommandTag, error) }
func send(ctx context.Context, tx Tx, runtimeStatement Statement) {
	tx.Exec(ctx, Write("update sessions set head_seq = $1", 42))
	tx.Exec(ctx, runtimeStatement)
}
`)
	want := map[string]string{
		`tx.Exec(ctx, Write("update sessions set head_seq = $1", 42))`: "update sessions set head_seq = $1",
		`tx.Exec(ctx, runtimeStatement)`:                               "(runtime statement)",
	}
	for _, r := range w.sql() {
		expr := r.From[0].Expr
		if name, ok := want[expr]; !ok || r.Name != name {
			t.Errorf("%s statement = %q, want %q", expr, r.Name, name)
		}
		delete(want, expr)
	}
	if len(want) != 0 {
		t.Fatalf("missing typed statement calls: %v", want)
	}
}

func TestSQLSkipsPGXExecThatFailsDuringArgumentEncoding(t *testing.T) {
	w := fixture(t, `require github.com/jackc/pgx/v5 v5.13.0`, `
import ("context"; "database/sql/driver"; "errors"; "github.com/jackc/pgx/v5")
var encodeError = errors.New("cannot encode the argument")
type rejectedArg struct{}
func (rejectedArg) Value() (driver.Value, error) { return nil, encodeError }
type acceptedArg struct{}
func (acceptedArg) Value() (driver.Value, error) { return "value", nil }
var _ driver.Valuer = rejectedArg{}
var _ driver.Valuer = acceptedArg{}
func send(ctx context.Context, conn *pgx.Conn) {
	args := make([]any, 0, 66)
	args = append(args, pgx.QueryExecModeExec)
	args = append(args, make([]any, 64)...)
	args = append(args, rejectedArg{})
	conn.Exec(ctx, "select $1", args...)
	conn.Exec(ctx, "select $1", pgx.QueryExecModeExec, rejectedArg{})
	conn.Exec(ctx, "select $1", pgx.QueryExecModeDescribeExec, rejectedArg{})
	conn.Exec(ctx, "select $1", pgx.QueryExecModeExec, acceptedArg{})
}
`)
	want := map[string]bool{
		`conn.Exec(ctx, "select $1", pgx.QueryExecModeDescribeExec, rejectedArg{})`: true,
		`conn.Exec(ctx, "select $1", pgx.QueryExecModeExec, acceptedArg{})`:         true,
	}
	for _, r := range w.sql() {
		expr := r.From[0].Expr
		if !want[expr] {
			t.Errorf("unexpected SQL crossing %q", expr)
		}
		delete(want, expr)
	}
	if len(want) != 0 {
		t.Fatalf("missing SQL crossings: %v", want)
	}
}
