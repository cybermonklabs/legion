package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A start queued before a stop must take no work after the resume: the row was built for the run
// the stop ended, and the issue's own todo opens a new one. Carried from the dropped lineage at
// 88684e83710332ad6e0de041da697812306942fa.
func TestAStartQueuedBeforeAStopTakesNoWorkAfterTheResume(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	rig.written("release", childAt("todo", 2))
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's release queued %d starts of its architect, want the one first start this test holds", starts)
	}
	rig.apply("root-parked", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog", HandedOver: true,
		Title: "root", Rank: "U"})
	reopenTheRoot(rig)
	setTheChildToTodo(rig)
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's architect has %d queued starts after the stop and both resumes, want the held start alone", starts)
	}

	called := len(rig.rt.Calls())
	rig.drain()
	if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
		t.Fatalf("the start queued before the stop launched the child's architect %+v after the resume, want it to take no work", launches)
	}
	if starts := rig.architectStarts(doorChild); starts != 0 {
		t.Fatalf("the child's architect still has %d queued starts, want the held start finished", starts)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Phase == phase.Done || got.Generation != 2 {
		t.Fatalf("the child after its own todo stands at %s, generation %d, want it re-entered at generation 2", got.Phase, got.Generation)
	}
}

func setTheChildToTodo(rig *childArchitectRig) {
	rig.t.Helper()
	child := readIssue(rig.t, rig.pool, doorChild)
	seq := child.LastDispatchSeq
	if child.DispatchStatus == "todo" {
		seq++
		rig.apply("child-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V", PersonActor: "smoke"})
	}
	rig.apply("child-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: seq + 1, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V", PersonActor: "smoke"})
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase == phase.Done || got.Tree != doorRoot || got.Generation != child.Generation+1 {
		rig.t.Fatalf("the child after a person's todo = %s in the tree of %s at generation %d, want it re-entered in the tree of %s at generation %d",
			got.Phase, got.Tree, got.Generation, doorRoot, child.Generation+1)
	}
}
