package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// A Dispatch update begins exclusive only where it is cross-tree by spec R2, with its reason on its
// census line (INFRA-6726's architect, dispatch://INFRA-9065/comment/aef47872-aae4-482b-ad11-46ea2cb82158):
// an update of a labelled issue the record does not hold is admission's grant (`admission`), and a
// labelled todo of a child whose tree's root is done moves the child to a root of its own
// (`tree_move`); each is read before the take (treelock.Scope.Admits, Moves) and falls back nowhere.
// An update that neither grants nor moves begins shared on its tree with no reason. The control
// answers every update's read before the take as cross-tree: the third update then begins exclusive
// too, and the test fails on its takes and its census line.
func TestADispatchUpdateBeginsExclusiveOnlyWhereItGrantsOrMoves(t *testing.T) {
	// Not parallel: treelock.UseHooks, the census reader and the default logger are the process's.
	const ended, child, live, unrecorded = "CAPTURE-1", "CAPTURE-2", "CAPTURE-3", "CAPTURE-9"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	seedLiveTree(t, pool, ended)
	seedTickMirror(t, pool, ended, "in_progress", 1)
	seedHeldChild(t, pool, child, ended)
	seedLiveTree(t, pool, live)
	seedTickMirror(t, pool, live, "in_progress", 1)
	if _, err := pool.Exec(context.Background(), `update issues set phase = 'done' where key = $1`, ended); err != nil {
		t.Fatalf("end %s: %v", ended, err)
	}
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	lines := censusLines(t)
	update := func(name, key, status string, seq int64) {
		t.Helper()
		before := len(fallbacks())
		fact := intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Rank: "A",
			ResolvedRepo: "acme/widgets", HandedOver: true}
		if _, err := intake.ApplyFact(markHold(context.Background(), name), w.pool, "dispatch", name, fact, w.handlers...); err != nil {
			// The handlers' answer to this fixture is not judged: the test judges the scope.
			t.Logf("%s: the handlers answered %v (not judged)", name, err)
		}
		if got := fallbacks()[before:]; len(got) != 0 {
			t.Errorf("%s fell back %v, want none", name, got)
		}
	}
	update("admission", unrecorded, "todo", 1)
	update("tree-move", child, "todo", 5)
	update("no-reason", live, "in_progress", 5)
	if got := takes.of("admission"); !slices.Equal(got, []string{"exclusive []"}) {
		t.Errorf("the update of unrecorded %s took %v, want the exclusive barrier alone", unrecorded, got)
	}
	if got := takes.of("tree-move"); !slices.Equal(got, []string{"exclusive []"}) {
		t.Errorf("the todo of %s, a child of the ended %s, took %v, want the exclusive barrier alone", child, ended, got)
	}
	if got := takes.of("no-reason"); !slices.Equal(got, []string{"trees [" + live + "]"}) {
		t.Errorf("the update of %s at work took %v, want its tree's key alone", live, got)
	}
	want := []string{"DispatchIssue\texclusive\t-\tadmission", "DispatchIssue\texclusive\t-\ttree_move", "DispatchIssue\tshared\t-\t-"}
	if got := lines(); !slices.Equal(got, want) {
		t.Errorf("the updates' census lines are %q, want %q", got, want)
	}
}
