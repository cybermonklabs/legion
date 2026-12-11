package claimwalk

import (
	"errors"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func plantSSA(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if _, ok := files["go.mod"]; !ok {
		files["go.mod"] = "module example\n\ngo 1.27.3\n"
	}
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestSSASameLineCallsKeepDistinctSourceSites(t *testing.T) {
	t.Parallel()
	root := plantSSA(t, map[string]string{"main.go": `package main
 type querier interface { Query(any, string, ...any) }
 func read(ctx any, tx querier) { tx.Query(ctx, "select token from claims"); tx.Query(ctx, "select token from claims") }
 func main() {}
`})
	result, err := walkSSA(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Statements) != 2 || result.Statements[0].Order != 1 || result.Statements[1].Order != 2 || result.Statements[0].Line != result.Statements[1].Line {
		t.Fatalf("two calls on one line must remain separate across both targets: %v", result.Statements)
	}
}

// Each read of a field is a free choice, tied to no other read of the same
// field, so the texts the walk lists hold each text the code can send: the
// four where both reads of each field agree.
func TestSSARepeatedFieldReadsAreFreeChoices(t *testing.T) {
	t.Parallel()
	var source strings.Builder
	source.WriteString("package main\ntype querier interface { Query(any, string, ...any) }\ntype flags struct { a, b bool }\nfunc read(ctx any, tx querier, f flags) {\nq := \"select token from claims where true\"\n")
	for _, suffix := range []string{"first", "again"} {
		for _, field := range []string{"a", "b"} {
			fmt.Fprintf(&source, "if f.%s { q += %q }\n", field, " and "+field+"_"+suffix)
		}
	}
	source.WriteString("tx.Query(ctx, q)\n}\nfunc main() {}\n")
	root := plantSSA(t, map[string]string{"main.go": source.String()})
	result, err := walkSSA(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, statement := range result.Statements {
		texts = append(texts, statement.Text)
	}
	for _, a := range []bool{false, true} {
		for _, b := range []bool{false, true} {
			sent := "select token from claims where true"
			for _, suffix := range []string{"first", "again"} {
				if a {
					sent += " and a_" + suffix
				}
				if b {
					sent += " and b_" + suffix
				}
			}
			if !slices.Contains(texts, sent) {
				t.Errorf("the walk lists %q, which does not hold %q", texts, sent)
			}
		}
	}
}

func TestSSAConstantCoverageIsPerSourceUse(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, extra string }{
		{"literal", `var _ = "select issue from claims"`},
		{"constant", `const unused = "select issue from claims"`},
		{"folded", `const table = "claims"; var _ = "select issue from " + table`},
		{"shared", `func unused() { var b string; b = selection; _ = b }`},
		{"fragment", `func fragment() string { return selection }; func unused() { fragment() }`},
		{"unused function", `func unused() { const query = "select issue from claims"; _ = query }`},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := plantSSA(t, map[string]string{"main.go": `package main
 type querier interface { Query(any, string, ...any) }
 const selection = "select token from claims"
 func read(ctx any, tx querier) { tx.Query(ctx, selection) }
 func main() {}
` + test.extra})
			result, err := walkSSA(root, "claims")
			var unread *UnreadUses
			if !errors.As(err, &unread) || len(result.Statements) != 1 || len(unread.Uses) == 0 {
				t.Fatalf("an unread source use must fail without losing the read statement: %v, %v", result, err)
			}
		})
	}
}

func TestSSACollectionInitializationOrder(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"later importer", "earlier imported init", "called writer", "goroutine writer"} {
		t.Run(mode, func(t *testing.T) {
			files := map[string]string{
				"defs/defs.go": `package defs
 var Queries = []string{"select token from claims"}
`,
				"store/store.go": `package store
 import ("example/defs"; "strings")
 type sqlText string
 var query = sqlText(strings.Join(defs.Queries, ";"))
 type querier interface { Query(any, string, ...any) }
 func Read(ctx any, tx querier) { tx.Query(ctx, string(query)) }
`,
				"main.go": "package main\nimport _ \"example/store\"\nfunc main() {}\n",
			}
			switch mode {
			case "later importer":
				files["later/later.go"] = "package later\nimport (_ \"example/store\"; \"example/defs\")\nfunc init() { defs.Queries[0] = \"select 1\" }\n"
				files["main.go"] = "package main\nimport _ \"example/later\"\nfunc main() {}\n"
			case "earlier imported init", "goroutine writer":
				call := "write()"
				if mode == "goroutine writer" {
					call = "go write()"
				}
				files["early/early.go"] = "package early\nimport \"example/defs\"\nfunc write() { defs.Queries[0] = \"select 1\" }\nfunc init() { " + call + " }\n"
				files["store/early.go"] = "package store\nimport _ \"example/early\"\n"
			case "called writer":
				files["store/writer.go"] = "package store\nimport \"example/defs\"\nfunc write() { defs.Queries[0] = \"select 1\" }\nfunc init() { write() }\n"
			}
			root := plantSSA(t, files)
			result, err := walkSSA(root, "claims")
			if mode == "later importer" {
				if err != nil || len(result.Statements) != 1 || result.Statements[0].Text != "select token from claims" {
					t.Fatalf("the later importing writer cannot change the earlier initializer's snapshot: %v, %v", result, err)
				}
			} else {
				var unread *UnreadUses
				if err == nil || errors.As(err, &unread) || !strings.Contains(err.Error(), filepath.Join(root, "store", "store.go")+":6") {
					t.Fatalf("an initializer-reachable writer must refuse the send: %v, %v", result, err)
				}
			}
		})
	}
}

func TestSSAExplicitReadingBoundsRefuseAtTheSend(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"depth", "combinations", "branches"} {
		t.Run(mode, func(t *testing.T) {
			var source strings.Builder
			source.WriteString("package main\ntype querier interface { Query(any, string, ...any) }\n")
			switch mode {
			case "depth":
				for i := range maxDepth + 2 {
					fmt.Fprintf(&source, "func clause%d() string { return clause%d() }\n", i, i+1)
				}
				fmt.Fprintf(&source, "func clause%d() string { return \"select token from claims\" }\n", maxDepth+2)
				source.WriteString("func read(ctx any, tx querier) { tx.Query(ctx, clause0()) }\n")
			case "combinations":
				// One more independent condition than the bound's bits: 2^n texts, more than
				// maxCombinations.
				var names []string
				for i := range bits.Len(maxCombinations) {
					names = append(names, fmt.Sprintf("c%d", i))
				}
				fmt.Fprintf(&source, "func read(ctx any, tx querier, %s bool) {\nq := \"select token from claims where true\"\n", strings.Join(names, ", "))
				for _, name := range names {
					fmt.Fprintf(&source, "if %s { q += %q }\n", name, " and "+name)
				}
				source.WriteString("tx.Query(ctx, q)\n}\n")
			case "branches":
				// The loop forces execution of the returned text. Each unread
				// condition forks once: one path returns, the other continues,
				// exceeding maxBranches without exponential work.
				fmt.Fprintf(&source, `func clause(choose bool) string {
	q := "select token from claims"
	for i := 0; i < %d; i++ {
		if choose { return q }
		q += " "
	}
	return q
}
func read(ctx any, tx querier, choose bool) { tx.Query(ctx, clause(choose)) }
`, maxBranches+1)
			}
			source.WriteString("func main() {}\n")
			root := plantSSA(t, map[string]string{"main.go": source.String()})
			result, err := Walk(root, "claims")
			var texts []string
			for _, statement := range result.Statements {
				texts = append(texts, statement.Text)
			}
			refusesAt(t, root, source.String(), "tx.Query", err, texts)
			marker := map[string]string{"depth": "maxDepth", "combinations": "maxCombinations", "branches": "maxBranches"}[mode]
			if !strings.Contains(err.Error(), marker) {
				t.Fatalf("%s must refuse the source send: %v", marker, err)
			}
		})
	}
}

// main gives expose the field of unstored, which no input code stores, so
// h.run does not resolve. unstored has a field holder lacks, so the two are
// not identical struct types and do not share the field holder's stores.
func TestSSAMethodExpressionsAreReadOrRefused(t *testing.T) {
	t.Parallel()
	for _, resolved := range []bool{true, false} {
		t.Run(fmt.Sprintf("resolved=%t", resolved), func(t *testing.T) {
			source := `package main
type querier interface { Query(any, string, ...any) }
type holder struct { run func(querier, any, string, ...any) }
func read(ctx any, tx querier, h holder) {
`
			if resolved {
				source += `query := querier.Query
 query(tx, ctx, "select token from claims")
`
			} else {
				source += `h.run(tx, ctx, "select token from claims")
`
			}
			source += "}\nfunc bind() holder { return holder{run: querier.Query} }\nfunc expose(raw func(querier, any, string, ...any)) holder { return holder{run: raw} }\ntype unstored struct { run func(querier, any, string, ...any); n int }\nfunc main() { var hooks unstored; _ = expose(hooks.run) }\n"
			root := plantSSA(t, map[string]string{"main.go": source})
			result, err := Walk(root, "claims")
			if resolved {
				if err != nil || len(result.Statements) != 1 || result.Statements[0].Text != "select token from claims" {
					t.Fatalf("a resolved method expression is a send: %v, %v", result, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "read sends at "+filepath.Join(root, "main.go")+":5") {
				t.Fatalf("an unresolved method-expression type must refuse its call: %v, %v", result, err)
			}
		})
	}
}

func TestSSADriverPrepareReadsDefinedStringVariables(t *testing.T) {
	t.Parallel()
	root := plantSSA(t, map[string]string{"main.go": `package main
import ("context"; "database/sql")
type sqlText string
var table sqlText = "claims"
func read(ctx context.Context, db *sql.DB) { db.PrepareContext(ctx, "select token from " + string(table)) }
func main() {}
`})
	result, err := Walk(root, "claims")
	if err != nil || len(result.Statements) != 1 || result.Statements[0].Text != "select token from claims" {
		t.Fatalf("PrepareContext's SQL, not its name or a literal elsewhere, must be read: %v, %v", result, err)
	}
}

// main gives expose the field of unstored, which no input code stores, so
// h.run does not resolve. unstored has a field holder lacks, so the two are
// not identical struct types and do not share the field holder's stores.
func TestSSAUnresolvedPrepareMethodExpressionRefuses(t *testing.T) {
	t.Parallel()
	root := plantSSA(t, map[string]string{"main.go": `package main
import ("context"; "database/sql")
type holder struct { run func(*sql.DB, context.Context, string) (*sql.Stmt, error) }
func read(h holder, db *sql.DB, ctx context.Context) { h.run(db, ctx, "select token from claims") }
func bind() holder { return holder{run: (*sql.DB).PrepareContext} }
func expose(raw func(*sql.DB, context.Context, string) (*sql.Stmt, error)) holder { return holder{run: raw} }
type unstored struct { run func(*sql.DB, context.Context, string) (*sql.Stmt, error); n int }
func main() { var hooks unstored; _ = expose(hooks.run) }
`})
	_, err := Walk(root, "claims")
	if err == nil || !strings.Contains(err.Error(), "read sends at "+filepath.Join(root, "main.go")+":4") {
		t.Fatalf("the complete driver method-expression type must refuse its unresolved call: %v", err)
	}
}

// A driver call that takes a string, is outside the non-statement list and
// has no recognized SQL parameter refuses at its line, naming the call.
func TestSSADriverCallWithNoSQLParameterRefusesNamingTheCall(t *testing.T) {
	t.Parallel()
	root := plantSSA(t, map[string]string{"main.go": `package main
import "database/sql"
func named() sql.NamedArg { return sql.Named("token", 1) }
func main() {}
`})
	_, err := Walk(root, "claims")
	if err == nil || !strings.Contains(err.Error(), "named sends at "+filepath.Join(root, "main.go")+":3 ") || !strings.Contains(err.Error(), "database/sql.Named") {
		t.Fatalf("a driver call with no recognized SQL parameter must refuse at its line, naming the call: %v", err)
	}
}

func TestSSAFiniteCollectionsKeepEscapingTwins(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"slice", "map", "field"} {
		for _, escaped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/escaped=%t", kind, escaped), func(t *testing.T) {
				source := "package main\ntype querier interface { Query(any, string, ...any) }\n"
				declaration, text, mutation, helper := "", "", "", ""
				switch kind {
				case "slice":
					declaration, text = `queries := []string{"select token from claims"}`, `queries[0]`
					mutation, helper = "change(queries)", `func change(values []string) { values[0] = "select 1" }`
				case "map":
					declaration, text = `queries := map[string]string{"read": "select token from claims"}`, `queries["read"]`
					mutation, helper = "change(queries)", `func change(values map[string]string) { values["read"] = "select 1" }`
				case "field":
					declaration, text = `query := struct{ sql string }{sql: "select token from claims"}`, `query.sql`
					mutation, helper = "change(&query)", `func change(value *struct{ sql string }) { value.sql = "select 1" }`
				}
				source += helper + "\nfunc read(ctx any, tx querier) {\n" + declaration + "\n"
				if escaped {
					source += mutation + "\n"
				}
				source += "tx.Query(ctx, " + text + ")\n}\nfunc main() {}\n"
				root := plantSSA(t, map[string]string{"main.go": source})
				result, err := Walk(root, "claims")
				if escaped {
					var unread *UnreadUses
					if err == nil || errors.As(err, &unread) || !strings.Contains(err.Error(), "sends at "+filepath.Join(root, "main.go")+":") {
						t.Fatalf("escaped collection memory must refuse the send: %v, %v", result, err)
					}
				} else if err != nil || len(result.Statements) != 1 || result.Statements[0].Text != "select token from claims" {
					t.Fatalf("closed local collection must read its exact text: %v, %v", result, err)
				}
			})
		}
	}
}

// The unchanged SQL field of a migrations.Migration value parameter is a
// migration where every value that reaches the parameter is an element of the
// list migrations.All gives. A pointer, a written field or value, a caller
// that gives another value and a function value that escapes its static
// calls each make the field a runtime text, which the walk lists or refuses,
// and none of them a migration.
func TestSSAMigrationExemptionRequiresTheEmbeddedList(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"embedded", "pointer", "written field", "written value", "another caller", "escaping"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			parameter, before, argument, more := "migration migrations.Migration", "", "migration", ""
			switch mode {
			case "pointer":
				parameter, argument = "migration *migrations.Migration", "&migration"
			case "written field":
				before = "migration.SQL = sql\n"
			case "written value":
				before = "migration = migrations.Migration{SQL: sql}\n"
			case "another caller":
				more = "func Read(ctx any, tx querier) {\napply(ctx, tx, migrations.Migration{SQL: \"select token from \" + strings.ToLower(\"CLAIMS\") + \" where runtime\"}, \"\")\n}\n"
			case "escaping":
				more = "var expose = apply\n"
			}
			store := "package store\nimport (\"strings\"; \"example/internal/store/migrations\")\nvar _ = strings.ToLower\ntype querier interface { Exec(any,string,...any) }\n" +
				"func apply(ctx any, tx querier, " + parameter + ", sql string) {\n" + before + "tx.Exec(ctx, migration.SQL)\n}\n" +
				"func Migrate(ctx any, tx querier) {\nall, _ := migrations.All()\nfor _, migration := range all {\napply(ctx, tx, " + argument + ", \"\")\n}\n}\n" + more
			root := plantSSA(t, map[string]string{
				"internal/store/migrations/migration.go": "package migrations\ntype Migration struct { SQL string }\nfunc All() ([]Migration, error) { return []Migration{{SQL: \"create table issues (key text)\"}}, nil }\n",
				"internal/store/store.go":                store,
				"main.go":                                "package main\nimport _ \"example/internal/store\"\nfunc main() {}\n",
			})
			result, err := Walk(root, "claims")
			switch mode {
			case "embedded":
				if err != nil || len(result.Migrations) != 1 || result.Migrations[0].Text != "{migration.SQL}" || len(result.Statements) != 0 {
					t.Fatalf("the send of an element of the embedded list is one migration entry: %v, %v", result, err)
				}
				return
			case "another caller":
				var texts []string
				for _, statement := range result.Statements {
					texts = append(texts, statement.Text)
				}
				var unread *UnreadUses
				if err == nil {
					holdsEveryText(t, texts, "select token from claims where runtime")
				} else if errors.As(err, &unread) || !strings.Contains(err.Error(), filepath.Join(root, "internal", "store", "store.go")+":") {
					t.Fatalf("the walk must list the runtime text or refuse it: %v, %q", err, texts)
				}
			}
			if len(result.Migrations) != 0 {
				t.Fatalf("a value that is no element of the embedded list gains the exemption: %v, %v", result, err)
			}
		})
	}
}

// The migrator reads the SQL of an element of the embedded list inside the
// callback it gives pgx.BeginFunc, which captures the migration parameter: the
// send is one migration entry where the callback only reads the captured
// variable. A callback that writes the variable or its SQL field makes the
// field a runtime text, which the walk lists or refuses, and no migration.
func TestSSAMigrationExemptionHoldsInTheMigratorsCallback(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"read", "field written", "variable written"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			written := ""
			switch mode {
			case "field written":
				written = "migration.SQL = \"select token from \" + strings.ToLower(\"CLAIMS\") + \" where runtime\"\n"
			case "variable written":
				written = "migration = migrations.Migration{SQL: \"select token from \" + strings.ToLower(\"CLAIMS\") + \" where runtime\"}\n"
			}
			store := `package store
import ("context"; "fmt"; "strings"; "github.com/jackc/pgx/v5"; "example/internal/store/migrations")
var _ = strings.ToLower
type Store struct{ conn *pgx.Conn }
func (s *Store) Migrate(ctx context.Context) (int, error) {
	all, err := migrations.All()
	if err != nil {
		return 0, err
	}
	return s.migrate(ctx, all)
}
func (s *Store) migrate(ctx context.Context, all []migrations.Migration) (int, error) {
	applied := 0
	for _, migration := range all {
		ran, err := s.apply(ctx, migration)
		if err != nil {
			return applied, fmt.Errorf("apply migration %s: %w", migration.Name, err)
		}
		if ran {
			applied++
		}
	}
	return applied, nil
}
func (s *Store) apply(ctx context.Context, migration migrations.Migration) (bool, error) {
	defer func() {
		release(migration.Name)
	}()
	ran := false
	err := pgx.BeginFunc(ctx, s.conn, func(tx pgx.Tx) error {
		if err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", 1); err != nil {
			return err
		}
		if migration.Version > 1<<31 {
			return nil
		}
		` + written + `if err := tx.Exec(ctx, migration.SQL); err != nil {
			return err
		}
		ran = true
		return nil
	})
	return ran, err
}
func release(name string) {}
`
			root := plantWithPGX(t, map[string]string{
				"internal/store/migrations/migration.go": "package migrations\ntype Migration struct {\n\tVersion int64\n\tName    string\n\tSQL     string\n}\nfunc All() ([]Migration, error) {\n\treturn []Migration{{Version: 1, Name: \"issues\", SQL: \"create table issues (key text)\"}}, nil\n}\n",
				"internal/store/store.go":                store,
				"main.go":                                "package main\nimport _ \"example/internal/store\"\nfunc main() {}\n",
			})
			result, err := Walk(root, "claims")
			if mode == "read" {
				if err != nil || len(result.Migrations) != 1 || result.Migrations[0].Text != "{migration.SQL}" || len(result.Statements) != 0 {
					t.Fatalf("the callback's send of an element of the embedded list is one migration entry: %v, %v", result, err)
				}
				return
			}
			var texts []string
			for _, statement := range result.Statements {
				texts = append(texts, statement.Text)
			}
			var unread *UnreadUses
			if err == nil {
				holdsEveryText(t, texts, "select token from claims where runtime")
			} else if errors.As(err, &unread) || !strings.Contains(err.Error(), filepath.Join(root, "internal", "store", "store.go")+":") {
				t.Fatalf("the walk must list the runtime text or refuse it: %v, %q", err, texts)
			}
			if len(result.Migrations) != 0 {
				t.Fatalf("a migration its callback writes gains the exemption: %v, %v", result, err)
			}
		})
	}
}

// The walk reads a migration's SQL field as a Migrations entry, not as a
// text, so it knows neither the field's characters nor its length: its len,
// a byte of it, an append of its bytes and an outside reader's result are
// each unread. Go sends "select token from claims" in each program below,
// where a branch reads the planted migration's SQL, so the walk must list
// that text or refuse the send, at its line, that carries pick's text. A row
// named for finite execution reaches it through its loop, whose branch
// writes the text the loop reads again; the reader reads the other rows.
func TestSSAMigrationSQLContentsAreUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, imports, pick string }{
		{"length in finite execution", "", `	name := "issues"
	for i := 0; i < 1; i++ {
		if len(sql) > 0 { name = "claims" }
	}
	return "select token from " + name
`},
		{"length in the reader", "", `	names := map[bool]string{false: "issues", true: "claims"}
	return "select token from " + names[len(sql) > 0]
`},
		{"append in finite execution", "", `	name := "issues"
	for i := 0; i < 1; i++ {
		if len(append([]byte(nil), sql...)) > 0 { name = "claims" }
	}
	return "select token from " + name
`},
		{"append in the reader", "", `	names := map[bool]string{false: "issues", true: "claims"}
	return "select token from " + names[len(append([]byte(nil), sql...)) > 0]
`},
		{"outside reader", "\t\"strings\"\n", `	names := map[bool]string{false: "issues", true: "claims"}
	return "select token from " + names[len(strings.ToLower(sql)) > 0]
`},
		{"index", "\t\"fmt\"\n", `	name := "issues"
	for i := 0; i < 1; i++ { name = fmt.Sprintf("%cla%s", sql[0], "ims") }
	return "select token from " + name
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := "package store\nimport (\n\t\"example/internal/store/migrations\"\n" + tc.imports + ")\n" +
				"type querier interface { Exec(any, string, ...any) }\n" +
				"func pick(sql string) string {\n" + tc.pick + "}\n" +
				"func apply(ctx any, tx querier, migration migrations.Migration) {\n\ttx.Exec(ctx, pick(migration.SQL))\n}\n" +
				"func Migrate(ctx any, tx querier) {\n\tall, _ := migrations.All()\n\tfor _, migration := range all { apply(ctx, tx, migration) }\n}\n"
			root := plantSSA(t, map[string]string{
				"internal/store/migrations/migration.go": "package migrations\ntype Migration struct { SQL string }\nfunc All() ([]Migration, error) { return []Migration{{SQL: \"create table issues (key text)\"}}, nil }\n",
				"internal/store/store.go":                store,
				"main.go":                                "package main\nimport (\n\t\"fmt\"\n\t\"example/internal/store\"\n)\ntype printer struct{}\nfunc (printer) Exec(_ any, sql string, _ ...any) { fmt.Println(sql) }\nfunc main() { store.Migrate(nil, printer{}) }\n",
			})
			result, err := Walk(root, "claims")
			var texts []string
			for _, statement := range result.Statements {
				texts = append(texts, statement.Text)
			}
			line := strings.Count(store[:strings.Index(store, "tx.Exec(ctx, pick(migration.SQL))")], "\n") + 1
			var unread *UnreadUses
			if err == nil {
				if !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, "select token from claims") }) {
					t.Fatalf("the walk passes the send at store.go:%d, which sends select token from claims, in silence: %q, %v", line, texts, result.Migrations)
				}
			} else if errors.As(err, &unread) || !strings.Contains(err.Error(), fmt.Sprintf(" sends at %s:%d ", filepath.Join(root, "internal", "store", "store.go"), line)) {
				t.Fatalf("the walk must list select token from claims or refuse the send at store.go:%d: %v, %q", line, err, texts)
			}
			if len(result.Migrations) != 0 {
				t.Fatalf("a text computed from a migration's SQL gains the exemption: %v, %v", result, err)
			}
		})
	}
}

// Only a slice with no high bound and an absent or known-zero low bound
// leaves migration SQL unchanged. Other slices, a nonzero or unread low
// bound's among them, refuse instead of claiming that the send still
// carries the embedded migration's whole SQL.
func TestSSAMigrationSlicesKeepOnlyUnchangedSQL(t *testing.T) {
	t.Parallel()
	for _, execute := range []bool{false, true} {
		for _, tc := range []struct {
			// declare declares the variables that cut reads, in the function
			// that cuts the SQL, and imports names the packages declare calls.
			name, imports, declare, cut string
			unchanged                   bool
		}{
			{name: "empty high bound", cut: "[:0]"},
			{name: "empty explicit bounds", cut: "[0:0]"},
			{name: "whole SQL", cut: "[:]", unchanged: true},
			{name: "zero low bound", cut: "[0:]", unchanged: true},
			{name: "nonzero low bound", cut: "[1:]"},
			{name: "unread low bound", imports: "\t\"strconv\"\n", declare: "n, _ := strconv.Atoi(\"1\")\n\t", cut: "[n:]"},
		} {
			t.Run(fmt.Sprintf("%s/finite execution=%t", tc.name, execute), func(t *testing.T) {
				t.Parallel()
				pick, declare, sql := "", tc.declare, "migration.SQL"+tc.cut
				if execute {
					pick = "func pick(sql string) string {\n\t" + tc.declare + "for i := 0; i < 1; i++ { sql = sql" + tc.cut + " }\n\treturn sql\n}\n"
					declare, sql = "", "pick(migration.SQL)"
				}
				send := "tx.Exec(ctx, " + sql + ")"
				store := "package store\nimport (\n\t\"example/internal/store/migrations\"\n" + tc.imports + ")\n" +
					"type querier interface { Exec(any, string, ...any) }\n" + pick +
					"func apply(ctx any, tx querier, migration migrations.Migration) {\n\t" + declare + send + "\n}\n" +
					"func Migrate(ctx any, tx querier) {\n\tall, _ := migrations.All()\n\tfor _, migration := range all { apply(ctx, tx, migration) }\n}\n"
				root := plantSSA(t, map[string]string{
					"internal/store/migrations/migration.go": "package migrations\ntype Migration struct { SQL string }\nfunc All() ([]Migration, error) { return []Migration{{SQL: \"create table issues (key text)\"}}, nil }\n",
					"internal/store/store.go":                store,
					"main.go":                                "package main\nimport _ \"example/internal/store\"\nfunc main() {}\n",
				})
				result, err := Walk(root, "claims")
				if tc.unchanged {
					if err != nil || len(result.Migrations) != 1 || result.Migrations[0].Text != "{migration.SQL}" || len(result.Statements) != 0 {
						t.Fatalf("a slice that leaves SQL unchanged must keep its one migration entry: %v, %v", result, err)
					}
					return
				}
				line := strings.Count(store[:strings.Index(store, send)], "\n") + 1
				var unread *UnreadUses
				if err == nil || errors.As(err, &unread) ||
					!strings.Contains(err.Error(), fmt.Sprintf(" sends at %s:%d ", filepath.Join(root, "internal", "store", "store.go"), line)) {
					t.Fatalf("a changed migration slice must refuse at store.go:%d without a migration entry: %v, %v", line, result, err)
				}
				if len(result.Migrations) != 0 {
					t.Fatalf("a changed migration slice gains the exemption: %v, %v", result, err)
				}
			})
		}
	}
}

// A callee is read by its type, not its name: a parameter named Join is no
// strings.Join and refuses, and Queue and a bound Query are each a send. A
// package value is read by its package's path: two packages whose paths end
// in the same element keep their own texts, and a write of the value from
// another package, through a dot import or under another package clause, or
// a //go:linkname that names it, refuses the send that reads it.
func TestSSATypedCalleesAndPackageValues(t *testing.T) {
	t.Parallel()
	t.Run("a package function name is a parameter", func(t *testing.T) {
		root := plantSSA(t, map[string]string{"main.go": `package main
type querier interface { Query(any,string,...any) }
func read(ctx any, tx querier, Join func([]string,string) string) {
 tx.Query(ctx, Join([]string{"select token from claims"}, ""))
}
func main() {}
`})
		_, err := Walk(root, "claims")
		if err == nil || !strings.Contains(err.Error(), "read sends at "+filepath.Join(root, "main.go")+":4") {
			t.Fatalf("an unresolved local function must not become strings.Join: %v", err)
		}
	})
	t.Run("same last package path element", func(t *testing.T) {
		root := plantSSA(t, map[string]string{
			"a/store/text.go": "package store\ntype SQL string\nvar Query SQL = \"select token from claims where token = $1\"\n",
			"b/store/text.go": "package store\ntype SQL string\nvar Query SQL = \"select token from claims where issue = $1\"\n",
			"main.go": `package main
import (a "example/a/store"; b "example/b/store")
type querier interface { Query(any,string,...any) }
func first(ctx any, tx querier) { tx.Query(ctx, string(a.Query)) }
func second(ctx any, tx querier) { tx.Query(ctx, string(b.Query)) }
func main() {}
`,
		})
		result, err := Walk(root, "claims")
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Statements) != 2 || result.Statements[0].Text != "select token from claims where token = $1" || result.Statements[1].Text != "select token from claims where issue = $1" {
			t.Fatalf("package values must use exact package identity: %v", result.Statements)
		}
	})
	t.Run("Queue and bound function value", func(t *testing.T) {
		root := plantSSA(t, map[string]string{"main.go": `package main
type querier interface { Query(any,string,...any); Queue(string) }
const table = "claims"
func read(ctx any, tx querier) {
 tx.Queue("select token from " + table)
 query := tx.Query
 query(ctx, "select issue from " + table)
}
func main() {}
`})
		result, err := Walk(root, "claims")
		if err != nil || len(result.Statements) != 2 {
			t.Fatalf("both typed entry forms must remain visible: %v, %v", result, err)
		}
	})
	for _, form := range []string{"dot import", "different package clause", "linkname in another package"} {
		t.Run(form, func(t *testing.T) {
			files := map[string]string{
				"defs/text.go": "package defs\ntype SQL string\nvar Query SQL = \"select token from claims\"\n",
				"main.go":      "package main\nimport _ \"example/read\"\nfunc main() {}\n",
				"read/read.go": "package read\nimport \"example/defs\"\ntype querier interface { Query(any,string,...any) }\nfunc Read(ctx any, tx querier) { tx.Query(ctx, string(defs.Query)) }\n",
			}
			if form == "dot import" {
				files["mutate/mutate.go"] = "package mutate\nimport . \"example/defs\"\nfunc Change() { Query = \"select 1\" }\n"
			} else if form == "different package clause" {
				files["mutate/mutate.go"] = "package unexpected\nimport \"example/defs\"\nfunc Change() { defs.Query = \"select 1\" }\n"
			} else {
				files["mutate/mutate.go"] = "package mutate\nimport _ \"unsafe\"\n//go:linkname linked example/defs.Query\nvar linked string\n"
			}
			files["main.go"] = "package main\nimport (_ \"example/read\"; _ \"example/mutate\")\nfunc main() {}\n"
			root := plantSSA(t, files)
			_, err := Walk(root, "claims")
			if err == nil || !strings.Contains(err.Error(), "Read sends at "+filepath.Join(root, "read", "read.go")+":4") {
				t.Fatalf("cross-package writes/directives must refuse the real send: %v", err)
			}
		})
	}
}

// A type assertion gives the asserted value where the dynamic type satisfies
// it, and a failing comma-ok assertion gives the zero value: the texts the
// walk lists hold each text the code sends. A value whose dynamic type the
// walk does not read refuses the send.
func TestSSATypeAssertionsFollowTheDynamicType(t *testing.T) {
	t.Parallel()
	const head = `package main
import "fmt"
type querier interface { Query(any, string, ...any) }
type clause string
var _ fmt.Stringer
`
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{
			name: "a failing comma-ok assertion gives the zero value",
			body: `func read(ctx any, tx querier) {
	var raw any = clause(" where token = $1")
	suffix, _ := raw.(string)
	tx.Query(ctx, "select token from claims"+suffix)
}`,
			want: []string{"select token from claims"},
		},
		{
			name: "a holding comma-ok assertion gives the value",
			body: `func read(ctx any, tx querier) {
	var raw any = " where token = $1"
	suffix, ok := raw.(string)
	if !ok {
		suffix = " where issue = $1"
	}
	tx.Query(ctx, "select token from claims"+suffix)
}`,
			want: []string{"select token from claims where token = $1"},
		},
		{
			name: "an interface assertion a method-less type fails",
			body: `func read(ctx any, tx querier) {
	var raw any = clause(" where token = $1")
	suffix := ""
	if _, ok := raw.(fmt.Stringer); ok {
		suffix = " where token = $1"
	}
	tx.Query(ctx, "select token from claims"+suffix)
}`,
			want: []string{"select token from claims"},
		},
		{
			name: "an unread dynamic type refuses",
			body: `func read(ctx any, tx querier, raw any) {
	suffix, _ := raw.(string)
	tx.Query(ctx, "select token from claims"+suffix)
}
var _ = read`,
		},
		{
			name: "a pointer of another type fails the assertion",
			body: `func read(ctx any, tx querier) {
	text := clause(" where token = $1")
	var raw any = &text
	suffix, _ := raw.(*string)
	if suffix == nil {
		tx.Query(ctx, "select token from claims")
	}
}`,
			want: []string{"select token from claims"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := head + tc.body + "\nfunc main() {}\n"
			root := plantSSA(t, map[string]string{"main.go": source})
			result, err := Walk(root, "claims")
			if tc.want == nil {
				line := strings.Count(source[:strings.Index(source, "tx.Query")], "\n") + 1
				var unread *UnreadUses
				if err == nil || errors.As(err, &unread) || !strings.Contains(err.Error(), fmt.Sprintf("read sends at %s:%d", filepath.Join(root, "main.go"), line)) {
					t.Fatalf("an assertion of an unread dynamic type must refuse the send: %v, %v", result.Statements, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, statement := range result.Statements {
				got = append(got, statement.Text)
			}
			for _, text := range tc.want {
				if !slices.Contains(got, text) {
					t.Fatalf("the walk listed %q, which does not hold %q", got, text)
				}
			}
		})
	}
}
