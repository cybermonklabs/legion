package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func launchesSince(rt *fake.Runtime, token claim.Token, after int) []fake.Call {
	var launches []fake.Call
	for _, call := range rt.Calls()[after:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			launches = append(launches, call)
		}
	}
	return launches
}

// This test fails on main and is kept failing on purpose.
// It fails at "the rerun child = admitted at generation 2, want planning": after its
// architect's rerun, the test expects the child back in its planning phase.
// Since dispatch://INFRA-3570, admission marks a first-phase child in_progress and leaves it in
// the admitted phase; nothing moves it to planning. Do not make this test pass by seeding plan rows
// that move the child to planning: it would then test the old admission path, not a child that the
// task workflow runs. dispatch://INFRA-10356 holds the open product question; INFRA-9179 the rig.
func TestAChildsArchitectsSessionEndsAtTheOwnersBacklogAndItsRerunResumesIt(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	before, started := machine.Claim(), readIssue(t, rig.pool, doorChild)
	if before.State != supervise.StateReady || before.Session != "ses-child-architect" || before.SessionFile != doorSessionFile("ses-child-architect") {
		t.Fatalf("the child's architect before the backlog = %+v, want it ready on the session it registered", before)
	}

	rig.dispatch.issue = childAt("backlog", 3)
	rig.apply("owner-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog",
		Title: doorChild, Parent: doorRoot, Rank: "V", ActorSession: "ses-root-architect"})
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Done || got.Status != "backlog" {
		t.Fatalf("the child after its owning architect's backlog = %s, %s; want it out of the workflow, done and in backlog", got.Phase, got.Status)
	}
	ended := rig.machine(doorChild, claim.RoleArchitect).Claim()
	if ended.State != supervise.StateQueued ||
		ended.Session != before.Session || ended.SessionFile != before.SessionFile || ended.Issue != doorChild {
		t.Fatalf("the child's architect after the backlog = %+v, want it queued with its session %s kept", ended, before.Session)
	}
	stops, releases := 0, 0
	for _, call := range rig.rt.Calls() {
		switch {
		case call.Method == "Stop" && call.Locator.Claim == token:
			stops++
		case call.Method == "Release" && call.Released.Claim == token:
			releases++
		}
	}
	if releases != 1 || stops != 0 {
		t.Fatalf("the backlog released the child's architect's process %d times and stopped it %d times, want one release and no stop", releases, stops)
	}

	called := len(rig.rt.Calls())
	rig.personMoves("rerun", childAt("todo", 4), doorRootArchitect)
	rig.personMoves("rerun-redelivered", childAt("todo", 4), doorRootArchitect)
	rig.drain()
	child := readIssue(t, rig.pool, doorChild)
	if child.Phase != phase.Planning || child.Generation <= started.Generation {
		t.Fatalf("the rerun child = %s at generation %d, want planning at a generation past %d", child.Phase, child.Generation, started.Generation)
	}
	if again := rig.machine(doorChild, claim.RoleArchitect); again != machine {
		t.Fatal("the rerun made the child's architect a new claim, want the claim whose session the backlog ended")
	}
	launches := launchesSince(rig.rt, token, called)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != before.SessionFile {
		t.Fatalf("the rerun launched the child's architect %+v, want one resume of the session file %s", launches, before.SessionFile)
	}
	resumed := machine.Claim()
	if resumed.Session != before.Session || resumed.SessionFile != before.SessionFile || resumed.State == supervise.StateQueued {
		t.Fatalf("the child's architect after the rerun = %+v, want it resumed on its session %s", resumed, before.Session)
	}

	rig.boot(doorChild, claim.RoleArchitect, before.Session)
	rig.drain()
	rig.personMoves("rerun-replayed-after-launch", childAt("todo", 4), doorRootArchitect)
	rig.drain()
	if got := launchesSince(rig.rt, token, called); len(got) != 1 {
		t.Fatalf("the duplicate resume delivery launched the child's architect %d times, want one launch total", len(got))
	}
	told := rig.noticesTo(doorChild)
	if len(told) < 2 || told[len(told)-1].Kind != "catch-up" || told[len(told)-1].CatchUp.Generation != child.Generation {
		t.Fatalf("the child's architect was published %+v, want its resumed launch's catch-up at generation %d last", told, child.Generation)
	}
}

func TestAPersonsStopOfTheParentHoldsAChildItsArchitectParkedUntilTheChildsOwnTodo(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	// The child's history in Dispatch is longer than its parent's here, so the notice of the root's
	// stop on the child's log and the root's stop it names are at different revisions.
	rig.personMoves("release", childAt("todo", 5), doorRootArchitect)
	rig.drain()
	rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	// Dispatch numbers each move after every event on the issue's log, so each move takes the next
	// revision the board holds.
	next := func(key string) int64 { return rig.board.revision(key) + 1 }
	backlog := next(doorChild)
	rig.dispatch.issue = childAt("backlog", backlog)
	rig.apply("owner-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: backlog, Type: "issue.updated", Status: "backlog",
		Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, ActorSession: "ses-root-architect", StatusChanged: true, ManagingParentPark: true})
	rig.drain()
	parked := readIssue(t, rig.pool, doorChild)
	if parked.Phase != phase.Done || parked.Status != "backlog" || parked.StoppedBy != "" {
		t.Fatalf("premise: the child after its owning architect's backlog = %s/%s stopped by %q; want it parked at done in backlog with no stop",
			parked.Phase, parked.Status, parked.StoppedBy)
	}

	root := func(status string, seq int64) intake.DispatchIssue {
		return intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, Title: "root",
			Rank: "U", HandedOver: true, PersonActor: "a-person", StatusChanged: true}
	}
	stop := next(doorRoot)
	rig.apply("person-stops-root", root("backlog", stop))
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.StoppedBy != doorRoot || got.Phase != phase.Done || got.Status != "backlog" {
		t.Fatalf("the child its architect parked, after a person's backlog of %s, = %s/%s stopped by %q; want it held by the stop of %s where it was parked",
			doorRoot, got.Phase, got.Status, got.StoppedBy, doorRoot)
	}
	wantTheChildsHoldAtTheNotice(rig, stop)
	called := len(rig.rt.Calls())
	rig.apply("person-resumes-root", root("todo", next(doorRoot)))
	rig.drain()
	if got := readIssue(t, rig.pool, doorRoot); got.StoppedBy != "" {
		t.Fatalf("premise: %s after its person's todo is stopped by %q, want its own stop ended", doorRoot, got.StoppedBy)
	}
	if got := readIssue(t, rig.pool, doorChild); got.StoppedBy != doorRoot || got.Phase != phase.Done || len(launchesSince(rig.rt, token, called)) != 0 {
		t.Fatalf("the child after its parent's resume = %s stopped by %q with launches %+v; want it still held by %s with nothing launched",
			got.Phase, got.StoppedBy, launchesSince(rig.rt, token, called), doorRoot)
	}

	// Dispatch refuses the architect's rerun of the child while the notice of a person's stop stands
	// on the child's log, and commits nothing for it, so the test sends nothing.
	before := rig.board.revision(doorChild)
	rerun := intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: before + 1, Type: "issue.updated", Status: "todo", Title: doorChild,
		Parent: doorRoot, Rank: "V", HandedOver: true, ActorSession: "ses-root-architect", StatusChanged: true}
	if !rig.board.refuses(rerun) {
		t.Fatal("Dispatch takes the architect's rerun of the child over the notice of a person's stop of its parent, want it refused")
	}

	child := func(status string, seq int64) intake.DispatchIssue {
		rig.dispatch.issue = childAt(status, seq)
		return intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status,
			Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, PersonActor: "a-person", StatusChanged: true}
	}
	rig.apply("person-resumes-child", child("todo", before+1))
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.StoppedBy != "" || got.Phase == phase.Done || got.Generation <= parked.Generation {
		t.Fatalf("the child after its own person's todo = %s at generation %d stopped by %q; want it back in the workflow at a generation past %d with no stop",
			got.Phase, got.Generation, got.StoppedBy, parked.Generation)
	}
}
