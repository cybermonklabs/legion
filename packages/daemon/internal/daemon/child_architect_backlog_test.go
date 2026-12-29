package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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

// applyResume applies a move to todo as the issue worker does: the custody write that ends a stop runs
// first, in the same transaction, and only for a move that clears the stop.
func (r *childArchitectRig) applyResume(id string, fact intake.DispatchIssue) {
	r.t.Helper()
	custody := taskLifecycleFactWrite(func(ctx context.Context, tx pgx.Tx, _ intake.Fact) error {
		current, err := r.records.Issue(ctx, tx, fact.Key)
		if err != nil || current == nil || !workflow.TodoMoveClearsStop(*current, fact) || !current.TodoClearsHold(fact.Seq) {
			return err
		}
		_, err = r.records.ResumeStopped(ctx, tx, fact.Key)
		return err
	})
	applyFact(r.t, r.pool, "test", id, fact, append([]intake.Handler{custody}, r.handlers...)...)
}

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
		Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, ActorSession: "ses-root-architect"})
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
	if child.Phase != phase.Admitted || child.Status != "in_progress" || child.Generation <= started.Generation {
		t.Fatalf("the rerun child = %s in %s at generation %d, want admitted and in_progress at a generation past %d",
			child.Phase, child.Status, child.Generation, started.Generation)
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
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	rig.dispatch.issue = childAt("backlog", 3)
	rig.apply("owner-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog",
		Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, ActorSession: "ses-root-architect"})
	rig.drain()
	parked := readIssue(t, rig.pool, doorChild)
	if parked.Phase != phase.Done || parked.Status != "backlog" || parked.StoppedBy != "" {
		t.Fatalf("premise: the child after its owning architect's backlog = %s/%s stopped by %q; want it parked at done in backlog with no stop",
			parked.Phase, parked.Status, parked.StoppedBy)
	}

	// The root has begun work, so each move of it carries the read of its event log since its record.
	root := func(status string, seq int64) intake.DispatchIssue {
		return intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, Title: "root",
			Rank: "U", HandedOver: true, PersonActor: "a-person", StatusChanged: true,
			TaskRootHistory: &intake.TaskRootHistoryRead{After: readIssue(t, rig.pool, doorRoot).LastDispatchSeq, Through: seq}}
	}
	rig.apply("person-stops-root", root("backlog", 2))
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.StoppedBy != doorRoot || got.Phase != phase.Done || got.Status != "backlog" {
		t.Fatalf("the child its architect parked, after a person's backlog of %s, = %s/%s stopped by %q; want it held by the stop of %s where it was parked",
			doorRoot, got.Phase, got.Status, got.StoppedBy, doorRoot)
	}
	// Dispatch writes the stop that reaches the child into the child's own log, and the issue worker records
	// its sequence: only a later todo of the child can end the stop.
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.records.HoldStopSeq(ctx, tx, doorChild, doorRoot, 4)
		return err
	}); err != nil {
		t.Fatalf("record the event that stops %s: %v", doorChild, err)
	}
	rig.applyResume("person-resumes-root", root("todo", 3))
	rig.drain()
	if got := readIssue(t, rig.pool, doorRoot); got.StoppedBy != "" {
		t.Fatalf("premise: %s after its person's todo is stopped by %q, want its own stop ended", doorRoot, got.StoppedBy)
	}

	called := len(rig.rt.Calls())
	rig.dispatch.issue = childAt("todo", 5)
	rig.applyResume("rerun", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated", Status: "todo",
		StatusChanged: true, Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, ActorSession: "ses-root-architect"})
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.StoppedBy != doorRoot || got.Phase != phase.Done || len(launchesSince(rig.rt, token, called)) != 0 {
		t.Fatalf("the child after its architect's rerun = %s stopped by %q with launches %+v; want it still held by %s with nothing launched",
			got.Phase, got.StoppedBy, launchesSince(rig.rt, token, called), doorRoot)
	}

	child := func(status string, seq int64) intake.DispatchIssue {
		rig.dispatch.issue = childAt(status, seq)
		return intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status,
			Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, PersonActor: "a-person", StatusChanged: true}
	}
	rig.apply("person-parks-child", child("backlog", 6))
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.StoppedBy != doorRoot || got.Phase != phase.Done {
		t.Fatalf("the child after its person's backlog = %s stopped by %q; want it still held by %s", got.Phase, got.StoppedBy, doorRoot)
	}
	rig.applyResume("person-resumes-child", child("todo", 7))
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.StoppedBy != "" || got.Phase == phase.Done || got.Generation <= parked.Generation {
		t.Fatalf("the child after its own person's todo = %s at generation %d stopped by %q; want it back in the workflow at a generation past %d with no stop",
			got.Phase, got.Generation, got.StoppedBy, parked.Generation)
	}
}
