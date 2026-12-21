package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testrank"
)

// A child whose first phase started gets its own architect for the rest of its run, even when its
// root leaves the workflow before the outbox reaches that architect's first start. That start is
// the plain one the child's first phase start queues after the child's branch row (workflow's
// gateOpened), and it finds no claim. A person moves the root out of the workflow before the outbox
// runs it, which closes the tree, and the outbox holds the start on its backoff with no claim
// created (childArchitectFirstStart, startRoot), where it finishes every other start of a member of
// a tree whose root is out of the workflow without acting, the planner's among them. The person then
// sets the root back to todo, which re-admits the tree and brings back, for each mid-phase member,
// the role of the phase it stands in, claim or none, and each other role that holds a claim (admit's
// startMidPhaseMembers): the child's planner, and not its architect, which is no phase's role here
// and holds no claim. So the held first start is the one row that gives the child its architect,
// and it must still be queued after the reopen. Had the outbox finished it, nothing would queue it
// again: a later phase start revives only a failed claim (workflow's reviveArchitect), and the
// child would run to its close with no architect of its own, which R1 allows only for a child
// started before the change (plan D9). TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain
// reads the held start act.
func TestAChildsArchitectFirstStartHeldByAParkIsQueuedWhenTheTreeReopens(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.written("release", childAt("todo", 2))
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Planning {
		t.Fatalf("the released child stands at %s, want planning", got.Phase)
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's first phase start queued %d architect starts, want one", starts)
	}

	// The root leaves the workflow before the outbox runs the child's rows, which closes its tree
	// (R41), and the outbox holds the child's architect start with no claim created.
	rig.apply("root-parked", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog", HandedOver: true,
		Title: "root", Rank: "U"})
	rig.drain()
	if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
		t.Fatal("the parked tree's child got an architect claim; want its first start held with no claim created while the tree does not run")
	}
	// The tree's close retires each claim of the tree, and its cleanup waits for that. The rig runs
	// no machine for the root's stored claims, so their retirement is written as the close lands
	// it, and the close's rows, which waited for it, are tried again at once rather than on their
	// backoff; the cleanup then confirms. A re-admission waits for that cleanup.
	if _, err := rig.pool.Exec(rig.ctx, `update claims set state = 'retired' where tree = $1`, doorRoot); err != nil {
		t.Fatalf("retire the stored claims of the tree of %s: %v", doorRoot, err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where kind = 'supervise' and payload->>'op' in ('suspend', 'tree_close')`); err != nil {
		t.Fatalf("make the close's rows due: %v", err)
	}
	rig.drain()
	var cleaned bool
	if err := rig.pool.QueryRow(rig.ctx, `select cleanup_confirmed_at is not null from tree_lifecycles where tree = $1`, doorRoot).Scan(&cleaned); err != nil || !cleaned {
		t.Fatalf("the cleanup of the tree of %s confirmed = %t (%v), want it confirmed once its claims retired", doorRoot, cleaned, err)
	}

	// The person sets the root back to todo: the tree is re-admitted with its children, and the
	// promotion that opens it again brings back each mid-phase member's roles that ran
	// (startMidPhaseMembers), once the admission pass that owes it has read the delivery rank.
	rig.apply("root-todo", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", HandedOver: true,
		Title: "root", Rank: "U"})
	settleOwedPasses(t, rig.pool, rig.handlers...)
	testrank.Drain(t, rig.pool, rig.handlers...)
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
		t.Fatalf("the reopened tree queued %d start of the child's planner and left no start of the child's own architect queued: its first phase start owed it one, and the parked tree's outbox created no claim for it", plannerStarts)
	}
}
