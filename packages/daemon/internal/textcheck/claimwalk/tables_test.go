package claimwalk

import (
	"errors"
	"reflect"
	"testing"
)

// A walk of several tables answers, for each, what a walk of that table alone answers: the same
// statements, migrations, calls and declarations, and the same unread uses. Reading the source
// once for every table changes what the walk loads and reads, never what it lists. The planted
// module sends a read of each table, one statement that reads both, a statement that reads
// neither and a named method call, and holds an unread text of issues alone. The control is that
// the two tables' answers differ, so an answer that gave every table one result fails.
func TestAWalkOfSeveralTablesListsWhatEachTablesOwnWalkLists(t *testing.T) {
	t.Parallel()
	root := plantSSA(t, map[string]string{"main.go": `package main
 type querier interface { Query(any, string, ...any) }
 const unread = "select key from issues"
 func read(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims")
	tx.Query(ctx, "select key from issues where key = $1", "A")
	tx.Query(ctx, "select c.token from claims c join issues i on i.key = c.issue")
	tx.Query(ctx, "select 1")
 }
 func main() {}
`})
	tables := []string{"claims", "issues"}
	walked, err := WalkTables(root, tables, "Query")
	var unread *UnreadTables
	if !errors.As(err, &unread) {
		t.Fatalf("the walk of both tables: %v, want the unread uses of issues", err)
	}
	for _, table := range tables {
		alone, aloneErr := walkSSA(root, table, "Query")
		if !reflect.DeepEqual(walked[table], alone) {
			t.Errorf("%s: the walk of both tables lists\n%+v\nand the walk of %s alone\n%+v", table, walked[table], table, alone)
		}
		var aloneUnread *UnreadUses
		errors.As(aloneErr, &aloneUnread)
		if !reflect.DeepEqual(unread.Tables[table], aloneUnread) {
			t.Errorf("%s: the walk of both tables reads unread uses %v, and the walk of %s alone %v", table, unread.Tables[table], table, aloneErr)
		}
	}
	if reflect.DeepEqual(walked["claims"].Statements, walked["issues"].Statements) {
		t.Fatalf("both tables list the same statements, so the comparison cannot tell one table's answer from another's: %+v", walked["claims"].Statements)
	}
}

// A refusal of a send refuses every table, as it refuses the walk of each table alone, and the
// walk returns no results. The planted helper escapes through a function value, so its text has
// no complete caller set (TestSSAOrdinaryTextParametersUseTheCompleteCallerSet).
func TestAWalkOfSeveralTablesRefusesWhatEachTablesOwnWalkRefuses(t *testing.T) {
	t.Parallel()
	root := plantSSA(t, map[string]string{"main.go": `package main
type querier interface { Query(any, string, ...any) }
func helper(ctx any, tx querier, query string) { tx.Query(ctx, query) }
func main() {}
type runner func(any, querier, string)
type holder struct { run runner }
var escaped = holder{run: helper}
`})
	_, aloneErr := walkSSA(root, "claims")
	if aloneErr == nil {
		t.Fatal("the walk of claims alone reads a text built from a parameter no caller gives")
	}
	walked, err := WalkTables(root, []string{"claims", "issues"})
	if err == nil || err.Error() != aloneErr.Error() || walked != nil {
		t.Fatalf("the walk of both tables: %v, %v; want no results and the refusal %v", walked, err, aloneErr)
	}
}
