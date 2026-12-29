package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Red on main, and left red on purpose: dispatch://INFRA-9179. Its rig fixture is repaired
// (the Dispatch workflow read, the task issue queue and each stop's notices), so what it now
// walls on is its premise, not its setup. Since dispatch://INFRA-3570 an admitted child is
// written in_progress with no phase move, so the phase start this test waits for never comes.
// Do not make it green by giving the child legacy plan rows: that covers no child architect.
func TestAHandedOverChildKeepsItsArchitectsSession(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)

	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	first := launchesSince(rig.rt, token, 0)
	if len(first) != 1 || first[0].Method != "Spawn" {
		t.Fatalf("the child's first phase start launched its architect %+v, want one spawn", first)
	}
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	before, started := machine.Claim(), readIssue(t, rig.pool, doorChild)
	if before.Tree != doorRoot || before.Session != "ses-child-architect" {
		t.Fatalf("the child's architect before the hand-over = %+v, want it in the tree of %s on its session", before, doorRoot)
	}

	rig.apply("root-done", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done",
		Title: "root", Rank: "U", HandedOver: true})
	rig.drain()
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Session != before.Session {
		t.Fatalf("the child's architect while its tree lingers = %+v, want it suspended with its session", got)
	}

	called := len(rig.rt.Calls())
	rig.apply("linger-end", intake.LingerExpired{Issue: doorRoot, Generation: 1})
	rig.drain()
	if !slices.ContainsFunc(rig.dispatch.handOvers, func(written string) bool { return strings.HasPrefix(written, doorChild+" todo") }) {
		t.Fatalf("the linger's end wrote the hand-overs %v, want %s handed to Legion as todo", rig.dispatch.handOvers, doorChild)
	}
	handed := readIssue(t, rig.pool, doorChild)
	if handed.Tree != doorChild || handed.Generation <= started.Generation || handed.HandedOverFrom != "" {
		t.Fatalf("the handed-over child = %#v, want it admitted as a root of its own at a generation past %d", handed, started.Generation)
	}
	rig.apply("handover-event", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo",
		Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, DaemonActor: true})
	rig.drain()
	after := rig.machine(doorChild, claim.RoleArchitect).Claim()
	if after.Tree != doorChild || after.Issue != doorChild || after.Session != before.Session || after.SessionFile != before.SessionFile {
		t.Fatalf("the child's architect after the hand-over = %+v, want it re-pointed at the tree of %s with its session %s kept", after, doorChild, before.Session)
	}
	launches := launchesSince(rig.rt, token, called)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != before.SessionFile {
		t.Fatalf("the hand-over launched the child's architect %+v, want one resume of the session file %s", launches, before.SessionFile)
	}
}
