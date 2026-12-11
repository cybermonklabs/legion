package claimwalk

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSSAValueCoreReadsConstantsPhisAndReturns(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const source = `package main

type querier interface { Query(any, string, ...any) }
const selection = "select token from claims"
type sqlText string
var table sqlText = "claims"
func clause(byIssue bool) string {
 if byIssue { return " where issue = $1" }
 return " where token = $1"
}
func read(ctx any, tx querier, byIssue bool) {
 issue := "$1"
 if byIssue { issue = "$2" }
 local := "a.issue = " + issue
 tx.Query(ctx, "select token from claims a where a.tree = "+issue+" and "+local)
 tx.Query(ctx, selection+clause(byIssue))
 tx.Query(ctx, "select token from "+string(table)+" where true")
}
func main() {}
`
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example\n\ngo 1.27.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := walkSSA(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, statement := range result.Statements {
		texts = append(texts, statement.Key()+"\t"+statement.Text)
	}
	want := []string{
		". read 1\tselect token from claims a where a.tree = $1 and a.issue = $1",
		". read 1\tselect token from claims a where a.tree = $2 and a.issue = $2",
		". read 2\tselect token from claims where issue = $1",
		". read 2\tselect token from claims where token = $1",
		". read 3\tselect token from claims where true",
	}
	for _, text := range want {
		if !slices.Contains(texts, text) {
			t.Errorf("SSA texts = %v, which do not hold %q", texts, text)
		}
	}
}

func TestSSAValueCoreExecutesFiniteSliceBuilders(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const source = `package main
import "strings"
type querier interface { Query(any, string, ...any) }
type sqlText string
func build(names []string) string {
 parts := make([]string, len(names))
 for i, name := range names {
  parts[i] = "'" + strings.ReplaceAll(name, "'", "''") + "'"
 }
 return "select token from claims where role in (" + strings.Join(parts, ", ") + ")"
}
var query = sqlText(build([]string{"reviewer", "it's"}))
func read(ctx any, tx querier) { tx.Query(ctx, string(query)) }
func main() {}
`
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example\n\ngo 1.27.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := walkSSA(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
	want := "select token from claims where role in ('reviewer', 'it''s')"
	if len(result.Statements) != 1 || result.Statements[0].Text != want {
		t.Fatalf("SSA builder texts = %v, want exactly %q", result.Statements, want)
	}
}

func TestSSAOrdinaryTextParametersUseTheCompleteCallerSet(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unreferenced", "static", "escaped"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			source := `package main
type querier interface { Query(any, string, ...any) }
func helper(ctx any, tx querier, query string) { tx.Query(ctx, query) }
func main() {}
`
			if mode == "static" {
				source += `func read(ctx any, tx querier) { helper(ctx, tx, "select token from claims where token = $1") }
`
			}
			if mode == "escaped" {
				source += `type runner func(any, querier, string)
type holder struct { run runner }
var escaped = holder{run: helper}
func expose(raw runner) holder { return holder{run: raw} }
func invoke(h holder, ctx any, tx querier, query string) { h.run(ctx, tx, query) }
`
			}
			if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example\n\ngo 1.27.3\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "main.go")
			if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
				t.Fatal(err)
			}
			result, err := walkSSA(root, "claims")
			switch mode {
			case "escaped":
				if err == nil || !strings.Contains(err.Error(), "helper sends at "+path+":3") {
					t.Fatalf("the escaping helper must refuse its inner Query: %v, %v", result, err)
				}
			case "unreferenced":
				if err != nil || len(result.Statements) != 0 {
					t.Fatalf("an unreferenced non-escaping parameter has no incoming text: %v, %v", result, err)
				}
			case "static":
				if err != nil {
					t.Fatal(err)
				}
				if len(result.Statements) != 1 || result.Statements[0].Key() != ". read 1" || result.Statements[0].Text != "select token from claims where token = $1" {
					t.Fatalf("the static caller must list its actual SQL: %v", result.Statements)
				}
			}
		})
	}
}
