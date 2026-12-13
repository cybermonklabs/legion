package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// A Dispatch update begins exclusive only where it is cross-tree by spec R2, with its reason on its
// census line (INFRA-6726's architect, dispatch://INFRA-9065/comment/aef47872-aae4-482b-ad11-46ea2cb82158):
// an update of a labelled issue the record does not hold is admission's grant (`admission`); a
// labelled todo of a child whose tree's root is done moves the child to a root of its own, and an
// update that sets or changes its issue's parent moves the issue to its new root's tree (both
// `tree_move`); each is read before the take (treelock.Scope.Admits, Moves) and falls back nowhere.
// An update that neither grants nor moves, its parent unchanged, begins shared on its tree with no
// reason. The control answers every update's move read as a move: the two updates that move
// nothing then begin exclusive too, and the test fails on their takes and census lines.
func TestADispatchUpdateBeginsExclusiveOnlyWhereItGrantsOrMoves(t *testing.T) {
	// Not parallel: treelock.UseHooks, the census reader and the default logger are the process's.
	const ended, child, live, liveChild, unrecorded = "CAPTURE-1", "CAPTURE-2", "CAPTURE-3", "CAPTURE-4", "CAPTURE-9"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	seedLiveTree(t, pool, ended)
	seedTickMirror(t, pool, ended, "in_progress", 1)
	seedHeldChild(t, pool, child, ended)
	seedLiveTree(t, pool, live)
	seedTickMirror(t, pool, live, "in_progress", 1)
	seedHeldChild(t, pool, liveChild, live)
	if _, err := pool.Exec(context.Background(), `update issues set phase = 'done' where key = $1`, ended); err != nil {
		t.Fatalf("end %s: %v", ended, err)
	}
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	lines := censusLines(t)
	update := func(name, key, parent, status string, seq int64) {
		t.Helper()
		before := len(fallbacks())
		fact := intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: "A",
			ResolvedRepo: "acme/widgets", HandedOver: true}
		if _, err := intake.ApplyFact(markHold(context.Background(), name), w.pool, "dispatch", name, fact, w.handlers...); err != nil {
			// The handlers' answer to this fixture is not judged: the test judges the scope.
			t.Logf("%s: the handlers answered %v (not judged)", name, err)
		}
		if got := fallbacks()[before:]; len(got) != 0 {
			t.Errorf("%s fell back %v, want none", name, got)
		}
	}
	update("admission", unrecorded, "", "todo", 1)
	update("tree-move", child, ended, "todo", 5)
	update("parent-change", live, ended, "in_progress", 5)
	update("no-reason", liveChild, live, "in_progress", 5)
	for name, want := range map[string][]string{"admission": {"exclusive []"}, "tree-move": {"exclusive []"},
		"parent-change": {"exclusive []"}, "no-reason": {"trees [" + live + "]"}} {
		if got := takes.of(name); !slices.Equal(got, want) {
			t.Errorf("the %s update took %v, want %v", name, got, want)
		}
	}
	want := []string{"DispatchIssue\texclusive\t-\tadmission", "DispatchIssue\texclusive\t-\ttree_move",
		"DispatchIssue\texclusive\t-\ttree_move", "DispatchIssue\tshared\t-\t-"}
	if got := lines(); !slices.Equal(got, want) {
		t.Errorf("the updates' census lines are %q, want %q", got, want)
	}
}
