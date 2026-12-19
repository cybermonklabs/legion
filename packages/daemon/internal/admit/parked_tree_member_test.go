package admit

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A member of a tree a person parked, its root in backlog at phase done, that a person then makes a
// child of a live tree in Dispatch joins that tree on the event of that move, in any phase, with
// every record of the parked tree beneath it (dispatch://INFRA-7180, #10603 in this world, where no
// release of children exists). Nothing but the move moves them: a pass leaves each where it stands,
// held with the word tree_parked. Each record moved takes its next generation in the live tree: a
// todo one enters admitted, and any other stands parked at done. The released member takes the
// parent Dispatch shows; every other record keeps its own. The rest of the parked tree stays. The
// live tree's architect is told the member joined, and so is the project's controller, which is
// told by name that the member already started and that it writes todo to run it again, since the
// architect writes a child's todo only from triage. The daemon writes nothing to Dispatch, and the
// controller's todo runs the member again at its next generation.
func TestAParkedTreesMemberAPersonMovesUnderALiveTreeJoinsItWithTheRecordsBeneathIt(t *testing.T) {
	t.Parallel()
	const parkedTree, member, child, grandchild, sibling = "LEGION-700", "LEGION-701", "LEGION-702", "LEGION-703", "LEGION-704"
	const controller = "ses-the-controller"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedOpenTree(t, pool, liveTree)
	putIssue(t, pool, treeMember(liveTreeChild, liveTree, liveTree, "A1", 1))
	root := closedRoot(parkedTree, 3)
	root.Status, root.DispatchStatus = "backlog", "backlog"
	putIssue(t, pool, root)
	// The member ran: it was implementing at the generation its root was parked at.
	working := treeMember(member, parkedTree, parkedTree, "F", 4)
	working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
	putIssue(t, pool, working)
	finished := treeMember(child, parkedTree, member, "F1", 2)
	finished.Phase, finished.Status, finished.DispatchStatus = phase.Done, "backlog", "backlog"
	putIssue(t, pool, finished)
	putIssue(t, pool, treeMember(grandchild, parkedTree, child, "F2", 1))
	putIssue(t, pool, treeMember(sibling, parkedTree, parkedTree, "G", 1))
	keys := []string{member, child, grandchild, sibling}
	before := snapshot(t, pool, keys...)

	for _, id := range []string{"tick-1", "tick-2"} {
		applyFact(t, pool, admission, id, intake.ControllerTick{})
		if got := snapshot(t, pool, keys...); !reflect.DeepEqual(got, before) {
			t.Fatalf("the records after %s = %#v, want them as they stood, %#v: only a person's move takes a member", id, got, before)
		}
		assertHeld(t, pool, admission, record.HeldTreeParked, member, grandchild, sibling)
	}

	// A person makes the member a child of the live tree's child in Dispatch.
	apply(t, pool, admission, "moved", intake.DispatchIssue{Key: member, ResolvedRepo: closedTreeRepo, Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: member, Parent: liveTreeChild, Rank: "F", HandedOver: handed, PersonActor: "alice"}, admission.engine)

	for _, want := range []struct {
		key, parent string
		at          phase.Phase
	}{
		{key: member, parent: liveTreeChild, at: phase.Done},
		{key: child, parent: member, at: phase.Done},
		{key: grandchild, parent: child, at: phase.Admitted},
	} {
		got, was := issue(t, pool, want.key), before[want.key]
		if got.Tree != liveTree || got.Phase != want.at || got.Generation != was.Generation+1 {
			t.Fatalf("%s = %#v, want it at %s in the tree of %s at generation %d", want.key, got, want.at, liveTree, was.Generation+1)
		}
		if got.Parent == nil || *got.Parent != want.parent {
			t.Fatalf("%s's parent = %v, want %s", want.key, got.Parent, want.parent)
		}
		if got.Repo != closedTreeRepo || got.DefaultBranch != closedTreeBranch {
			t.Fatalf("%s = %#v, want it on the repository it was recorded with, %s at %s", want.key, got, closedTreeRepo, closedTreeBranch)
		}
		if lifecycleRows(t, pool, want.key) != 0 {
			t.Fatalf("%s has a tree lifecycle of its own, want none: the move made a root of none of them", want.key)
		}
	}
	if got := issue(t, pool, sibling); !reflect.DeepEqual(got, before[sibling]) {
		t.Fatalf("%s after the move = %#v, want it as it stood, %#v: the move takes the records beneath the member alone", sibling, got, before[sibling])
	}
	joined := member + " joined the tree of " + liveTree + " from the parked tree of " + parkedTree
	notices := joinedNotices(t, pool, member)
	if len(notices) != 1 || !strings.HasPrefix(notices[0], joined) || !strings.Contains(notices[0], member+" already started") {
		t.Fatalf("child-status notices of %s = %q, want one that starts %q and names %s as already started", member, notices, joined, member)
	}
	var told []string
	for _, got := range effects(t, pool) {
		if notice, ok := got.payload.(record.ControllerNotice); ok && got.issue == member && notice.Kind == "tree-member-moved" {
			told = append(told, notice.Reason)
		}
	}
	if len(told) != 1 || !strings.HasPrefix(told[0], joined) || !strings.Contains(told[0], "the controller writes "+member+" todo") {
		t.Fatalf("tree-member-moved notices of %s = %q, want one that starts %q and says the controller writes %s todo", member, told, joined, member)
	}
	if writes := dispatchWrites(t, pool); writes != 0 {
		t.Fatalf("Dispatch writes after the move = %d, want none: the move writes the records alone", writes)
	}
	assertHeld(t, pool, admission, record.HeldTreeParked, sibling)

	// The controller writes the member todo, which runs it again in the live tree.
	if _, err := pool.Exec(context.Background(), `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
		values ('legion', 'x', 1, $1, 'x', now())`, controller); err != nil {
		t.Fatal(err)
	}
	apply(t, pool, admission, "controller-todo", intake.DispatchIssue{Key: member, ResolvedRepo: closedTreeRepo, Seq: 3, Type: "issue.updated",
		Status: "todo", StatusChanged: true, StatusBefore: "in_progress", Title: member, Parent: liveTreeChild, Rank: "F", HandedOver: handed,
		ActorSession: controller}, admission.engine)
	if got := issue(t, pool, member); got.Tree != liveTree || got.Status != "todo" || got.Phase == phase.Done || got.Generation != before[member].Generation+2 {
		t.Fatalf("%s after the controller's todo = %#v, want it run again in the tree of %s at generation %d", member, got, liveTree, before[member].Generation+2)
	}
}
