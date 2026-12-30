package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This test fails on main and is kept failing on purpose.
// It fails at "the released child stands at admitted, want planning": the test
// expects the released child to enter its planning phase at once.
// Since dispatch://INFRA-3570, admission marks a first-phase child in_progress and leaves it in
// the admitted phase; nothing moves it to planning. Do not make this test pass by seeding plan rows
// that move the child to planning: it would then test the old admission path, not a child that the
// task workflow runs. dispatch://INFRA-10356 holds the open product question; INFRA-9179 the rig.
func TestAChildsArchitectFirstStartHeldByALingerIsQueuedWhenTheTreeReopens(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted || got.Status != "in_progress" {
		t.Fatalf("the released child stands %s at %s, want in_progress at admitted", got.Status, got.Phase)
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's first phase start queued %d architect starts, want one", starts)
	}

	rig.apply("root-closed", rootMove(rig, "issue.closed", "done"))
	rig.drain()
	if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
		t.Fatal("the lingering tree's child got an architect claim; want its first start held with no claim created while the tree lingers")
	}

	rig.apply("root-todo", rootMove(rig, "issue.updated", "todo"))
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted || got.Tree != doorRoot {
		t.Fatalf("the child after the root's reopen = %s in the tree of %s, want admitted in the tree of %s", got.Phase, got.Tree, doorRoot)
	}
	if root := readIssue(t, rig.pool, doorRoot); root.Lingers() || root.Generation <= 1 {
		t.Fatalf("the root after its reopen = %s at %s generation %d lingering until %v; the scenario did not reach the tree's re-admission",
			root.Status, root.Phase, root.Generation, root.LingerUntil)
	}
	if starts := rig.architectStarts(doorChild); starts == 0 {
		t.Fatal("the reopened tree left no start of the child's own architect queued: its admission owed it one, and the lingering tree's outbox created no claim for it")
	}
}
