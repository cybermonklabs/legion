package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAChildsArchitectFirstStartHeldByALingerIsQueuedWhenTheTreeReopens(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	// The release admits the child: the task workflow, not admission, starts its first phase (R69, spec.md:479).
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted || got.Status != "in_progress" {
		t.Fatalf("the released child stands %s at %s, want admitted in progress", got.Status, got.Phase)
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's first phase start queued %d architect starts, want one", starts)
	}

	rig.rootMoves("root-parked", 3, "backlog")
	rig.drain()
	if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
		t.Fatal("the lingering tree's child got an architect claim; want its first start held with no claim created while the tree lingers")
	}

	rig.rootMoves("root-todo", 4, "todo")
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted || got.Tree != doorRoot {
		t.Fatalf("the child after the root's reopen = %s in the tree of %s, want admitted in the tree of %s", got.Phase, got.Tree, doorRoot)
	}
	if starts := rig.architectStarts(doorChild); starts == 0 {
		t.Fatal("the reopened tree left no start of the child's own architect queued: its admission owed it one, and the lingering tree's outbox created no claim for it")
	}
}
