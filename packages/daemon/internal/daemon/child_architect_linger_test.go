package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestAChildsArchitectFirstStartHeldByALingerIsQueuedWhenTheTreeReopens(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.written("release", childAt("todo", 2))
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Planning {
		t.Fatalf("the released child stands at %s, want planning", got.Phase)
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's first phase start queued %d architect starts, want one", starts)
	}

	rig.apply("root-parked", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog", HandedOver: true,
		Title: "root", Rank: "U"})
	rig.drain()
	if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
		t.Fatal("the lingering tree's child got an architect claim; want its first start held with no claim created while the tree lingers")
	}

	rig.apply("root-todo", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", HandedOver: true,
		Title: "root", Rank: "U"})
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Planning || got.Tree != doorRoot {
		t.Fatalf("the child after the root's reopen = %s in the tree of %s, want planning in the tree of %s", got.Phase, got.Tree, doorRoot)
	}
	var plannerStarts int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'planner'`, doorChild).Scan(&plannerStarts); err != nil {
		t.Fatalf("count the planner starts of %s: %v", doorChild, err)
	}
	if plannerStarts == 0 {
		t.Fatal("the reopened tree queued no start of the child's planner; the scenario did not reach the reopen's restart of its mid-phase members")
	}
	if starts := rig.architectStarts(doorChild); starts == 0 {
		t.Fatalf("the reopened tree queued %d start of the child's planner and left no start of the child's own architect queued: its first phase start owed it one, and the lingering tree's outbox created no claim for it", plannerStarts)
	}
}
