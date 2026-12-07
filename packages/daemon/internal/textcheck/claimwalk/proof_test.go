package claimwalk

import (
	"errors"
	"fmt"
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

func TestSSARepeatedFieldsShareControlChoices(t *testing.T) {
	var source strings.Builder
	source.WriteString("package main\ntype querier interface { Query(any, string, ...any) }\ntype flags struct { a, b, c, d bool }\nfunc read(ctx any, tx querier, f flags) {\nq := \"select token from claims where true\"\n")
	for _, suffix := range []string{"first", "again"} {
		for _, field := range []string{"a", "b", "c", "d"} {
			fmt.Fprintf(&source, "if f.%s { q += %q }\n", field, " and "+field+"_"+suffix)
		}
	}
	source.WriteString("tx.Query(ctx, q)\n}\nfunc main() {}\n")
	root := plantSSA(t, map[string]string{"main.go": source.String()})
	result, err := walkSSA(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Statements) != 16 {
		t.Fatalf("four immutable fields must have sixteen, not 256 independent-use choices: %d", len(result.Statements))
	}
	for _, statement := range result.Statements {
		for _, field := range []string{"a", "b", "c", "d"} {
			if strings.Contains(statement.Text, field+"_first") != strings.Contains(statement.Text, field+"_again") {
				t.Errorf("the same field changed between reads: %s", statement.Text)
			}
		}
	}
}

func TestSSAConstantCoverageIsPerSourceUse(t *testing.T) {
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
	for _, mode := range []string{"depth", "combinations"} {
		t.Run(mode, func(t *testing.T) {
			var source strings.Builder
			source.WriteString("package main\ntype querier interface { Query(any, string, ...any) }\n")
			if mode == "depth" {
				for i := range maxDepth + 2 {
					fmt.Fprintf(&source, "func clause%d() string { return clause%d() }\n", i, i+1)
				}
				fmt.Fprintf(&source, "func clause%d() string { return \"select token from claims\" }\n", maxDepth+2)
				source.WriteString("func read(ctx any, tx querier) { tx.Query(ctx, clause0()) }\n")
			} else {
				source.WriteString("func read(ctx any, tx querier, a,b,c,d,e,f,g bool) {\nq := \"select token from claims where true\"\n")
				for _, name := range []string{"a", "b", "c", "d", "e", "f", "g"} {
					fmt.Fprintf(&source, "if %s { q += %q }\n", name, " and "+name)
				}
				source.WriteString("tx.Query(ctx, q)\n}\n")
			}
			source.WriteString("func main() {}\n")
			root := plantSSA(t, map[string]string{"main.go": source.String()})
			_, err := Walk(root, "claims")
			marker := "maxDepth"
			if mode == "combinations" {
				marker = "maxCombinations"
			}
			if err == nil || !strings.Contains(err.Error(), marker) || !strings.Contains(err.Error(), "sends at "+filepath.Join(root, "main.go")+":") {
				t.Fatalf("%s must refuse the source send: %v", marker, err)
			}
		})
	}
}

func TestSSAMethodExpressionsAreReadOrRefused(t *testing.T) {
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
			source += "}\nfunc bind() holder { return holder{run: querier.Query} }\nfunc expose(raw func(querier, any, string, ...any)) holder { return holder{run: raw} }\nfunc main() {}\n"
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

func TestSSAUnresolvedPrepareMethodExpressionRefuses(t *testing.T) {
	root := plantSSA(t, map[string]string{"main.go": `package main
import ("context"; "database/sql")
type holder struct { run func(*sql.DB, context.Context, string) (*sql.Stmt, error) }
func read(h holder, db *sql.DB, ctx context.Context) { h.run(db, ctx, "select token from claims") }
func bind() holder { return holder{run: (*sql.DB).PrepareContext} }
func expose(raw func(*sql.DB, context.Context, string) (*sql.Stmt, error)) holder { return holder{run: raw} }
func main() {}
`})
	_, err := Walk(root, "claims")
	if err == nil || !strings.Contains(err.Error(), "read sends at "+filepath.Join(root, "main.go")+":4") {
		t.Fatalf("the complete driver method-expression type must refuse its unresolved call: %v", err)
	}
}

func TestSSAFiniteCollectionsKeepEscapingTwins(t *testing.T) {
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

func TestSSAMigrationExemptionRequiresUnchangedValueParameter(t *testing.T) {
	for _, mode := range []string{"value", "pointer", "written field", "written value"} {
		t.Run(mode, func(t *testing.T) {
			parameter, before := "migration migrations.Migration", ""
			switch mode {
			case "pointer":
				parameter = "migration *migrations.Migration"
			case "written field":
				before = "migration.SQL = sql\n"
			case "written value":
				before = "migration = migrations.Migration{SQL: sql}\n"
			}
			files := map[string]string{
				"internal/store/migrations/migration.go": "package migrations\ntype Migration struct { SQL string }\n",
				"internal/store/store.go":                "package store\nimport \"example/internal/store/migrations\"\ntype querier interface { Exec(any,string,...any) }\nfunc apply(ctx any, tx querier, " + parameter + ", sql string) {\n" + before + "tx.Exec(ctx, migration.SQL)\n}\nvar expose = apply\n",
				"main.go":                                "package main\nimport _ \"example/internal/store\"\nfunc main() {}\n",
			}
			root := plantSSA(t, files)
			result, err := Walk(root, "claims")
			if mode == "value" {
				if err != nil || len(result.Migrations) != 1 || result.Migrations[0].Text != "{migration.SQL}" || len(result.Statements) != 0 {
					t.Fatalf("an unchanged exact value parameter is one migration entry: %v, %v", result, err)
				}
			} else if len(result.Migrations) != 0 || err == nil {
				t.Fatalf("a pointer or reassigned migration must not gain an exemption: %v, %v", result, err)
			}
		})
	}
}

func TestSSARoundFiveTypedForms(t *testing.T) {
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

// A type assertion gives the asserted value only where the dynamic type
// satisfies it. A failing comma-ok assertion gives the zero value, so the
// bounded suffix of a value of another type is never sent; a value whose
// dynamic type the walk does not read refuses the send.
func TestSSATypeAssertionsFollowTheDynamicType(t *testing.T) {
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
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the walk listed %q, want exactly %q", got, tc.want)
			}
		})
	}
}
