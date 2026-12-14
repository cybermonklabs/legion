package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// pausedChild is the rig's child released, its architect booted on ses-child-architect, then moved
// to backlog by a person, with the outbox run once the move applied.
func pausedChild(t *testing.T, rig *childArchitectRig) (before record.Issue, architect supervise.Claim) {
	t.Helper()
	rig.written("release", childAt("todo", 2))
	rig.drain()
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	before, architect = *readIssue(t, rig.pool, doorChild), machine.Claim()
	rig.dispatch.issue = childAt("backlog", 3)
	rig.apply("person-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()
	return before, architect
}

func calls(rig *childArchitectRig, method string) int {
	return len(slices.DeleteFunc(rig.rt.Calls(), func(c fake.Call) bool { return c.Method != method }))
}

// (a) A child in its run moved to backlog by a person is paused, not taken out: its generation,
// phase and claims stay, its work is saved through a live role's shim, its architect's process
// stops with its session kept, and its slot is given back.
func TestABacklogMoveSavesTheChildsWorkStopsItsAgentsAndGivesBackItsSlot(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.rt.ScriptSavedWork(doorChild, []shimwire.SavedRef{{Ref: "refs/heads/legion-saved/LEGION-2/legion-2", Commit: strings.Repeat("a", 40)}})
	before, architect := pausedChild(t, rig)

	got := readIssue(t, rig.pool, doorChild)
	if got.Phase != before.Phase || got.Generation != before.Generation || got.Status != record.BacklogStatus {
		t.Fatalf("the child after the backlog = %s at generation %d, %s; want %s at %d in backlog", got.Phase, got.Generation, got.Status, before.Phase, before.Generation)
	}
	if got.Backlog == nil || got.Backlog.SavedAt == nil || got.SavedWorkGeneration != before.Generation {
		t.Fatalf("the child's pause = %+v, saved work of generation %d; want a saved pause of generation %d", got.Backlog, got.SavedWorkGeneration, before.Generation)
	}
	if calls(rig, "SaveWorkspaceWork") == 0 {
		t.Fatal("the backlog saved nothing through a role's shim")
	}
	stopped := rig.machine(doorChild, claim.RoleArchitect).Claim()
	if stopped.State != supervise.StateSuspended || stopped.SuspendedBy != supervise.SuspendedByDaemon || stopped.Session != architect.Session {
		t.Fatalf("the child's architect after the backlog = %+v, want it stopped by the daemon with its session %s kept", stopped, architect.Session)
	}
	if slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the paused child still holds its admission slot after its save")
	}
}

// (b) A save that fails keeps the pod, the agents and the slot, shows why and tells the owner once;
// the next save that succeeds stops the agents and frees the slot.
func TestAFailedBacklogSaveKeepsTheSlotAndShowsWhyUntilASaveSucceeds(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.rt.FailSaveWorkspaceWork(doorChild, errors.New("push refused by origin"))
	pausedChild(t, rig)

	got := readIssue(t, rig.pool, doorChild)
	if got.Backlog == nil || got.Backlog.SavedAt != nil || !strings.Contains(got.Backlog.SaveFailure, "push refused by origin") {
		t.Fatalf("the child's pause after a failed save = %+v, want it unsaved with the failure", got.Backlog)
	}
	if !slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the child gave back its slot while its save fails")
	}
	if state := rig.machine(doorChild, claim.RoleArchitect).Claim().State; state == supervise.StateSuspended {
		t.Fatal("the child's architect stopped while its work is unsaved")
	}
	told := append(rig.noticesTo(doorChild), rig.noticesTo(doorRoot)...)
	if !slices.ContainsFunc(told, func(n record.Notice) bool { return n.Kind == record.BacklogSaveFailedNotice }) {
		t.Fatalf("the notices published = %+v, want the owner told the save failed", told)
	}

	rig.rt.FailSaveWorkspaceWork(doorChild, nil)
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1 and kind = $2`, doorChild, string(record.OutboxKindIssueBundle)); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Backlog.SavedAt == nil {
		t.Fatalf("the child's pause after a save that succeeded = %+v, want it saved", got.Backlog)
	}
	if slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the child still holds its slot after its save succeeded")
	}
}

// (c) A todo brings the paused child back at the same generation and phase once admission gives it
// a slot: its architect resumes on its session, and the launch asks the shim to restore the saved
// work.
func TestATodoBringsThePausedChildBackAtTheSameGenerationAndResumesItsClaims(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.rt.ScriptSavedWork(doorChild, []shimwire.SavedRef{{Ref: "refs/heads/legion-saved/LEGION-2/legion-2", Commit: strings.Repeat("a", 40)}})
	before, architect := pausedChild(t, rig)
	called := len(rig.rt.Calls())

	rig.dispatch.issue = childAt("todo", 4)
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()

	got := readIssue(t, rig.pool, doorChild)
	if got.Generation != before.Generation || got.Phase != before.Phase || got.Backlog != nil {
		t.Fatalf("the child after the todo = %s at generation %d, pause %+v; want %s at %d with no pause", got.Phase, got.Generation, got.Backlog, before.Phase, before.Generation)
	}
	if !slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the returned child holds no slot")
	}
	launches := launchesSince(rig.rt, architect.Token, called)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != architect.SessionFile || !launches[0].Spec.RestoreSavedWork {
		t.Fatalf("the todo launched the child's architect %+v, want one resume of %s that restores the saved work", launches, architect.SessionFile)
	}
}

// (d) A root moved to backlog takes the same path: it is paused at its generation, and its tree
// does not linger.
func TestARootMovedToBacklogIsPausedAndItsTreeDoesNotLinger(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	before := readIssue(t, rig.pool, doorRoot)
	rig.apply("root-backlog", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "U", HandedOver: true})
	rig.drain()

	got := readIssue(t, rig.pool, doorRoot)
	if got.Lingers() || got.Phase != before.Phase || got.Generation != before.Generation || got.Backlog == nil {
		t.Fatalf("the root after its backlog = %s at %d, linger %v, pause %+v; want it paused at %s and %d with no linger",
			got.Phase, got.Generation, got.LingerUntil, got.Backlog, before.Phase, before.Generation)
	}
}

// (e) Nothing starts a paused child: not the controller's tick, a boot's resume by rule nor a
// project's resume.
func TestNothingStartsAPausedChild(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	_, architect := pausedChild(t, rig)
	called := len(rig.rt.Calls())

	rig.apply("tick", intake.ControllerTick{})
	rig.apply("boot", intake.DaemonBooted{})
	rig.apply("resumed", intake.ProjectResumed{})
	rig.drain()

	if launches := launchesSince(rig.rt, architect.Token, called); len(launches) != 0 {
		t.Fatalf("the paused child's architect was launched %+v, want nothing started", launches)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Status != record.BacklogStatus {
		t.Fatalf("the child = %+v, want it still paused in backlog", got)
	}
}

// (f) The owning architect's backlog on its child is set back: only a person or the project
// controller pauses work.
func TestTheOwningArchitectsBacklogOnItsChildIsSetBack(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.written("release", childAt("todo", 2))
	rig.drain()
	rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	before := readIssue(t, rig.pool, doorChild)

	rig.dispatch.issue = childAt("backlog", 3)
	rig.apply("owner-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog",
		Title: doorChild, Parent: doorRoot, Rank: "V", ActorSession: "ses-root-architect"})
	rig.drain()

	got := readIssue(t, rig.pool, doorChild)
	if got.Backlog != nil || got.Phase != before.Phase || got.Status != before.Status {
		t.Fatalf("the child after its owning architect's backlog = %s, %s, pause %+v; want it running as %s, %s", got.Phase, got.Status, got.Backlog, before.Phase, before.Status)
	}
	if state := rig.machine(doorChild, claim.RoleArchitect).Claim().State; state == supervise.StateSuspended {
		t.Fatal("the owning architect's backlog stopped the child's architect")
	}
	told := append(rig.noticesTo(doorChild), rig.noticesTo(doorRoot)...)
	if !slices.ContainsFunc(told, func(n record.Notice) bool {
		return strings.Contains(n.Reason, "only a person or the project controller pauses work")
	}) {
		t.Fatalf("the notices published = %+v, want the architect told that only a person or the controller pauses work", told)
	}
}
