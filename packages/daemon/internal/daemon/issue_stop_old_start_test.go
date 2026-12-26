package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start queued before a stop must take no work after the resume: the row was built for the run
// the stop ended, and the issue's own todo opens a new one.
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

// The retry half of the same case. Here the claim keeps its session through the stop, so the held
// start is a retry of a live claim rather than a first start, and it reaches the runtime by Resume
// rather than Spawn.
func TestARetryQueuedBeforeAStopTakesNoWorkAfterTheResume(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	rig.written("release", childAt("todo", 2))
	rig.drain()
	rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	held, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
		Generation: 1, Task: "Continue the design."}, time.Now())
	if err != nil {
		t.Fatalf("build the start the child's architect is owed before the stop: %v", err)
	}

	rig.apply("root-parked", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog", HandedOver: true,
		Title: "root", Rank: "U"})
	rig.drain()
	if got := rig.machine(doorChild, claim.RoleArchitect).Claim(); got.State != supervise.StateQueued || got.Session != "ses-child-architect" {
		t.Fatalf("the child's architect after the stop = %s with session %q, want it queued with its session kept, so a start of it is a retry: the case's premise",
			got.State, got.Session)
	}
	reopenTheRoot(rig)
	setTheChildToTodo(rig)

	called := len(rig.rt.Calls())
	if err := rig.runner.execute(rig.ctx, held); err != nil {
		t.Fatalf("the start held from before the stop = %v, want it finished without acting", err)
	}
	if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
		t.Fatalf("the start held from before the stop retried the child's architect %+v after the resume, want no launch", launches)
	}
	if got := rig.machine(doorChild, claim.RoleArchitect).Claim(); got.State != supervise.StateQueued {
		t.Fatalf("the child's architect after the held start = %s, want it still queued", got.State)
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
