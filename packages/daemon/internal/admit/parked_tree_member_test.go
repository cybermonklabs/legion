package admit

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const parkedTree, parkedMember, parkedChild, parkedGrandchild, parkedSibling = "LEGION-700", "LEGION-701", "LEGION-702", "LEGION-703", "LEGION-704"

// A member of a tree a person parked, its root in backlog at phase done, that a person then makes a
// child of a live tree in Dispatch joins that tree on the event of that move, in any phase, with
// every record of the parked tree beneath it (dispatch://INFRA-7180, #10603 in this world, where no
// release of children exists). Nothing but the move moves them: a pass leaves each where it stands,
// held with the word tree_parked. Each record moved takes its next generation in the live tree: a
// todo one enters admitted, and any other stands parked at done. The released member takes the
// parent Dispatch shows; every other record keeps its own. The rest of the parked tree stays. The
// live tree's architect is told the member joined and who moved it, and so is the project's
// controller, which is told by name that the member already started and, since a person moved it,
// that the controller writes it todo to run it again: the architect writes a child's todo only
// from triage. The daemon writes nothing to Dispatch, and the controller's todo runs the member
// again at its next generation.
func TestAParkedTreesMemberAPersonMovesUnderALiveTreeJoinsItWithTheRecordsBeneathIt(t *testing.T) {
	t.Parallel()
	const controller = "ses-the-controller"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	before := seedParkedMember(t, pool)
	keys := []string{parkedMember, parkedChild, parkedGrandchild, parkedSibling}

	for _, id := range []string{"tick-1", "tick-2"} {
		applyFact(t, pool, admission, id, intake.ControllerTick{})
		if got := snapshot(t, pool, keys...); !reflect.DeepEqual(got, before) {
			t.Fatalf("the records after %s = %#v, want them as they stood, %#v: only a move in Dispatch takes a member", id, got, before)
		}
		assertHeld(t, pool, admission, record.HeldTreeParked, parkedMember, parkedGrandchild, parkedSibling)
	}

	// A person makes the member a child of the live tree's child in Dispatch.
	apply(t, pool, admission, "moved", intake.DispatchIssue{Key: parkedMember, ResolvedRepo: closedTreeRepo, Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: parkedMember, Parent: liveTreeChild, Rank: "F", HandedOver: handed, PersonActor: "alice"}, admission.engine)

	for _, want := range []struct {
		key, parent string
		at          phase.Phase
	}{
		{key: parkedMember, parent: liveTreeChild, at: phase.Done},
		{key: parkedChild, parent: parkedMember, at: phase.Done},
		{key: parkedGrandchild, parent: parkedChild, at: phase.Admitted},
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
	if got := issue(t, pool, parkedSibling); !reflect.DeepEqual(got, before[parkedSibling]) {
		t.Fatalf("%s after the move = %#v, want it as it stood, %#v: the move takes the records beneath the member alone", parkedSibling, got, before[parkedSibling])
	}
	joined := parkedMember + " joined the tree of " + liveTree + " from the parked tree of " + parkedTree + ", moved there by alice, a person"
	architect, told := movedNotices(t, pool)
	if len(architect) != 1 || !strings.HasPrefix(architect[0], joined) || !strings.Contains(architect[0], parkedMember+" already started") {
		t.Fatalf("child-status notices of %s = %q, want one that starts %q and names %s as already started", parkedMember, architect, joined, parkedMember)
	}
	restart := "the controller writes " + parkedMember + " todo with set_status to run it again"
	if len(told) != 1 || told[0] != architect[0] || !strings.Contains(told[0], restart) {
		t.Fatalf("tree-member-moved notices of %s = %q, want one, in the architect's words, that says %q", parkedMember, told, restart)
	}
	if writes := dispatchWrites(t, pool); writes != 0 {
		t.Fatalf("Dispatch writes after the move = %d, want none: the move writes the records alone", writes)
	}
	assertHeld(t, pool, admission, record.HeldTreeParked, parkedSibling)

	// The controller writes the member todo, which runs it again in the live tree.
	if _, err := pool.Exec(context.Background(), `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
		values ('legion', 'x', 1, $1, 'x', now())`, controller); err != nil {
		t.Fatal(err)
	}
	apply(t, pool, admission, "controller-todo", intake.DispatchIssue{Key: parkedMember, ResolvedRepo: closedTreeRepo, Seq: 3, Type: "issue.updated",
		Status: "todo", StatusChanged: true, StatusBefore: "in_progress", Title: parkedMember, Parent: liveTreeChild, Rank: "F", HandedOver: handed,
		ActorSession: controller}, admission.engine)
	if got := issue(t, pool, parkedMember); got.Tree != liveTree || got.Status != "todo" || got.Phase == phase.Done || got.Generation != before[parkedMember].Generation+2 {
		t.Fatalf("%s after the controller's todo = %#v, want it run again in the tree of %s at generation %d", parkedMember, got, liveTree, before[parkedMember].Generation+2)
	}
}

// An architect taking a parked tree's member in under its own live tree, an agent session's
// re-parent in Dispatch that Dispatch takes, moves the member with the records beneath it as a
// person's move does: the daemon's tree is a copy of Dispatch's. Its restart is not the same act.
// The notices name the session that moved it and say it is no person, and the controller is told
// that the move is a request to move a child, which it decides: it writes the started member todo
// only if it takes the request, never on the move's word alone.
func TestAParkedTreesMemberAnArchitectTakesInJoinsItAndItsRestartIsTheControllersDecision(t *testing.T) {
	t.Parallel()
	const architectSession = "ses-live-architect"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	before := seedParkedMember(t, pool)

	apply(t, pool, admission, "taken-in", intake.DispatchIssue{Key: parkedMember, ResolvedRepo: closedTreeRepo, Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: parkedMember, Parent: liveTreeChild, Rank: "F", HandedOver: handed, ActorSession: architectSession}, admission.engine)

	for _, key := range []string{parkedMember, parkedChild, parkedGrandchild} {
		if got := issue(t, pool, key); got.Tree != liveTree || got.Generation != before[key].Generation+1 {
			t.Fatalf("%s after the architect's take-in = %#v, want it in the tree of %s at generation %d", key, got, liveTree, before[key].Generation+1)
		}
	}
	joined := parkedMember + " joined the tree of " + liveTree + " from the parked tree of " + parkedTree + ", moved there by the session " + architectSession + ", not a person"
	architect, told := movedNotices(t, pool)
	if len(architect) != 1 || !strings.HasPrefix(architect[0], joined) {
		t.Fatalf("child-status notices of %s = %q, want one that starts %q", parkedMember, architect, joined)
	}
	decides := "a request to move a child, which the controller decides"
	if len(told) != 1 || told[0] != architect[0] || !strings.Contains(told[0], decides) {
		t.Fatalf("tree-member-moved notices of %s = %q, want one, in the architect's words, that says the move is %q", parkedMember, told, decides)
	}
	if restart := "the controller writes " + parkedMember + " todo with set_status to run it again"; strings.Contains(told[0], restart) {
		t.Fatalf("tree-member-moved notice of %s = %q, says %q: an agent's move restarts nothing on its own word", parkedMember, told[0], restart)
	}
	if writes := dispatchWrites(t, pool); writes != 0 {
		t.Fatalf("Dispatch writes after the take-in = %d, want none", writes)
	}
}

// seedParkedMember records a live tree (liveTree, with liveTreeChild) and a tree a person parked,
// parkedTree in backlog at phase done, whose member parkedMember ran (implementing), with
// parkedChild done and parkedGrandchild beneath it, and parkedSibling beside it. It is each
// parked record as it stands.
func seedParkedMember(t *testing.T, pool *pgxpool.Pool) map[string]record.Issue {
	t.Helper()
	seedOpenTree(t, pool, liveTree)
	putIssue(t, pool, treeMember(liveTreeChild, liveTree, liveTree, "A1", 1))
	root := closedRoot(parkedTree, 3)
	root.Status, root.DispatchStatus = "backlog", "backlog"
	putIssue(t, pool, root)
	working := treeMember(parkedMember, parkedTree, parkedTree, "F", 4)
	working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
	putIssue(t, pool, working)
	finished := treeMember(parkedChild, parkedTree, parkedMember, "F1", 2)
	finished.Phase, finished.Status, finished.DispatchStatus = phase.Done, "backlog", "backlog"
	putIssue(t, pool, finished)
	putIssue(t, pool, treeMember(parkedGrandchild, parkedTree, parkedChild, "F2", 1))
	putIssue(t, pool, treeMember(parkedSibling, parkedTree, parkedTree, "G", 1))
	return snapshot(t, pool, parkedMember, parkedChild, parkedGrandchild, parkedSibling)
}

// movedNotices is the reason of each child-status notice to the architect of parkedMember, and of
// each tree-member-moved notice to the controller about it.
func movedNotices(t *testing.T, pool *pgxpool.Pool) (architect, controller []string) {
	t.Helper()
	architect = joinedNotices(t, pool, parkedMember)
	for _, got := range effects(t, pool) {
		if notice, ok := got.payload.(record.ControllerNotice); ok && got.issue == parkedMember && notice.Kind == record.TreeMemberMovedNotice {
			controller = append(controller, notice.Reason)
		}
	}
	return architect, controller
}
