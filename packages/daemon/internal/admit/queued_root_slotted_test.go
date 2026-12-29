package admit

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestACarriedRootHoldingItsRowStandsInTheLineAndOpensItsTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	const carried = "LEGION-200"

	carriedRoot(t, pool, carried, phase.Implementing, "B")
	takeSlot(t, pool, carried)

	assertWaiting(t, pool, []string{carried})

	tick(t, pool, admission, "tick")

	if !treeOpen(t, pool, carried) {
		t.Fatalf("the tree of the carried root %s is closed after a pass with a row free: a root holding the row of the tree it "+
			"left is in the line, and its promotion opens the tree of its own", carried)
	}
	if got := issue(t, pool, carried); got.Status != "in_progress" {
		t.Fatalf("the carried root = %#v, want in_progress: its promotion writes the status of a tree that runs", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: carried, Index: 0, AdmittedAt: fixedNow}})

	tick(t, pool, admission, "tick-again")

	assertSlots(t, pool, []record.Slot{{Issue: carried, Index: 0, AdmittedAt: fixedNow}})
	if got := issue(t, pool, carried); got.Status != "in_progress" || got.HandedOverFrom != "" {
		t.Fatalf("the carried root = %#v after a second pass, want it still in_progress with the mark of its arrival cleared", got)
	}
	assertWaiting(t, pool, nil)
}

func TestACarriedRootPastItsReviewHoldsNoRowAndStillOpensItsTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const carried = "LEGION-200"

	seedSlotted(t, pool, "LEGION-100", "A")
	carriedRoot(t, pool, carried, phase.Accepting, "B")

	assertWaiting(t, pool, []string{carried})

	tick(t, pool, admission, "tick")

	if !treeOpen(t, pool, carried) {
		t.Fatalf("the tree of the carried root %s is closed after the pass: a candidate standing in accepting takes no row, "+
			"so the cap holds it back for nothing", carried)
	}
	if got := issue(t, pool, carried); got.Status != "in_progress" {
		t.Fatalf("the carried root = %#v, want in_progress: its promotion writes the status of a tree that runs", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, nil)
}

func TestAStartedRootSetBackToTodoHoldingItsRowIsNotPromotedAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	const root = "LEGION-300"

	putIssue(t, pool, record.Issue{Key: root, Tree: root, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: "a root the daemon started", Phase: phase.Admitted,
		Generation: 1, Status: "todo", Rank: "A", HandedOver: true})
	seedMirror(t, pool, root, "todo")
	seedLifecycle(t, pool, root)
	takeSlot(t, pool, root)

	assertWaiting(t, pool, nil)

	tick(t, pool, admission, "tick")

	assertWaiting(t, pool, nil)
	got := issue(t, pool, root)
	if got.Status != "todo" || got.Phase != phase.Admitted {
		t.Fatalf("the started root = %#v after the pass, want it left at admitted in todo: its architect is writing the spec, "+
			"and nothing of this pass promotes a root the daemon has already started", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
	var architectStarts int
	for _, queued := range effects(t, pool) {
		request, ok := queued.payload.(record.SuperviseRequest)
		if ok && queued.issue == root && request.Op == "start" && request.Role == claim.RoleArchitect {
			architectStarts++
		}
	}
	if architectStarts != 0 {
		t.Fatalf("the pass queued %d architect starts for %s, want none: its architect is already writing the spec, and a second "+
			"start would put two of them on one root", architectStarts, root)
	}
}
