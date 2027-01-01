package actors

import (
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// spawned is a rig whose issue LEGION-208 has a running actor, with its tester started and each
// of its roles connected, and the actor's owner record and Agent Substrate paths.
func spawned(t *testing.T) (*rig, Owner, atefake.Paths) {
	t.Helper()
	g := newRig(t)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	paths, err := g.ate.Paths(&ateapi.ObjectRef{Atespace: owner.Atespace, Name: owner.Name})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(paths.Volume); err != nil {
		t.Fatalf("the actor's volume %s: %v", paths.Volume, err)
	}
	return g, owner, paths
}

func (g *rig) answerSavedList(uid string, answer shimwire.LauncherSavedListResult) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holds[uid] = answer
}

func (g *rig) answerWorkspace(uid string, answer shimwire.WorkspaceWorkResult) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.workspace[uid] = answer
}

// requireKept fails unless the actor, its volume and its live record are all still there.
func (g *rig) requireKept(owner Owner, paths atefake.Paths, after string) {
	g.t.Helper()
	if _, ok := g.actorState(owner); !ok {
		g.t.Fatalf("after %s, Agent Substrate no longer holds actor %s (uid %s), want it kept", after, owner.Name, owner.UID)
	}
	if _, err := os.Stat(paths.Volume); err != nil {
		g.t.Fatalf("after %s, the actor's volume %s: %v, want it kept", after, paths.Volume, err)
	}
	if live := g.owner(owner.Key); live.UID != owner.UID || live.Deleting() {
		g.t.Fatalf("after %s, the owner record is %+v, want the live record of uid %s, not intended deleted", after, live, owner.UID)
	}
}

// requireDeleted fails unless Agent Substrate holds no actor of the name, its volume is gone, and
// its record is closed for reason.
func (g *rig) requireDeleted(owner Owner, paths atefake.Paths, reason DeleteReason) {
	g.t.Helper()
	if _, err := g.client.GetActor(g.ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name}); !errors.Is(err, substrate.ErrGone) {
		g.t.Fatalf("GetActor of the deleted actor %s: %v, want ErrGone", owner.Name, err)
	}
	if _, err := os.Stat(paths.Volume); !errors.Is(err, os.ErrNotExist) {
		g.t.Fatalf("the deleted actor's volume %s: %v, want it gone", paths.Volume, err)
	}
	record, ok := g.owners.record(owner.Name)
	if !ok || !record.closed || record.DeleteReason != reason {
		g.t.Fatalf("the deleted actor's record is %+v (found %t), want it closed for %s", record, ok, reason)
	}
}

// v-saved-report-keeps-disk: an issue actor that holds a saved report with no final answer, a saved
// request its launcher cannot read, or unpushed work keeps its actor and volume through cleanup; the
// daemon alerts naming the issue, and cleanup waits. Once nothing holds it, cleanup deletes the
// actor, its volume is gone, and its record is closed. The control is a cleanup that reads only
// the unpushed work (the saved list skipped): it deletes the actor that holds a saved report.
func TestASavedReportKeepsTheActorAndItsVolumeThroughCleanup(t *testing.T) {
	t.Parallel()
	g, owner, paths := spawned(t)
	saved := time.Now().Add(-time.Minute).UTC()
	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{Holds: []shimwire.LauncherSavedHold{{Slot: "tester", Key: "turn-7", SavedAt: saved}}})

	err := g.r.CleanupTree(g.ctx, testTree)
	if err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "tester/turn-7") {
		t.Fatalf("CleanupTree = %v, want a wait that names the saved report tester/turn-7", err)
	}
	g.requireKept(owner, paths, "a cleanup held by a saved report")
	alerts := g.alerts.all()
	if !slices.ContainsFunc(alerts, func(a string) bool {
		return strings.HasPrefix(a, "actor-cleanup-held "+testIssue+": ") && strings.Contains(a, "tester/turn-7")
	}) {
		t.Fatalf("alerts %q, want an actor-cleanup-held alert naming %s and its saved report", alerts, testIssue)
	}

	var held *runtime.ActorHeldError
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); !errors.As(err, &held) || held.Issue != testIssue || !slices.Equal(held.Keys, []string{"tester/turn-7"}) {
		t.Fatalf("DeleteRescuedIssueActor = %v, want an ActorHeldError of %s naming tester/turn-7", err, testIssue)
	}
	g.requireKept(owner, paths, "a rescued delete held by a saved report")

	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{Unread: []string{"request-3.json"}})
	if err := g.r.CleanupTree(g.ctx, testTree); err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "request-3.json") {
		t.Fatalf("CleanupTree = %v, want a wait that names the unread request-3.json", err)
	}
	g.requireKept(owner, paths, "a cleanup held by an unread saved request")

	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{Error: "the saved directory cannot be read"})
	if err := g.r.CleanupTree(g.ctx, testTree); err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "the saved directory cannot be read") {
		t.Fatalf("CleanupTree = %v, want a wait that names the launcher's list error", err)
	}
	g.requireKept(owner, paths, "a cleanup whose saved list failed")

	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{})
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("CleanupTree with nothing held = %v, want the actor deleted", err)
	}
	g.requireDeleted(owner, paths, DeleteCleanup)
	if _, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || live {
		t.Fatalf("a live record of %s after its cleanup (%v), want none", testIssue, err)
	}
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("a second CleanupTree = %v, want nothing to do", err)
	}
}

// Unpushed work holds a cleanup, and not a rescued delete: an operator's rescue says that the work
// is saved elsewhere. The control is a rescued delete that reads the saved list no more: it deletes
// the actor that holds a saved report (TestASavedReportKeepsTheActorAndItsVolumeThroughCleanup).
func TestUnpushedWorkHoldsACleanupAndNotARescuedDelete(t *testing.T) {
	t.Parallel()
	g, owner, paths := spawned(t)
	g.answerWorkspace(owner.UID, shimwire.WorkspaceWorkResult{Changed: true})
	err := g.r.CleanupTree(g.ctx, testTree)
	if err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "unpushed work") {
		t.Fatalf("CleanupTree = %v, want a wait for the unpushed work", err)
	}
	g.requireKept(owner, paths, "a cleanup held by unpushed work")

	g.answerWorkspace(owner.UID, shimwire.WorkspaceWorkResult{Count: 2, Commits: []string{strings.Repeat("a", 40), strings.Repeat("b", 40)}})
	if err := g.r.CleanupTree(g.ctx, testTree); err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "2 commits") {
		t.Fatalf("CleanupTree = %v, want a wait for the two unpushed commits", err)
	}
	g.requireKept(owner, paths, "a cleanup held by unpushed commits")

	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("DeleteRescuedIssueActor = %v, want the actor deleted: a rescue reads no unpushed work", err)
	}
	g.requireDeleted(owner, paths, DeleteRescued)
}

// An actor whose launcher is not connected cannot list its saved reports, so it is held.
func TestAnActorWhoseLauncherIsNotConnectedIsHeld(t *testing.T) {
	t.Parallel()
	g, owner, paths := spawned(t)
	link := g.r.links.Link(owner.UID, owner.UID)
	if link == nil {
		t.Fatal("the running actor has no launcher link")
	}
	link.Close()
	var held *runtime.ActorHeldError
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); !errors.As(err, &held) || !strings.Contains(held.Reason, "not connected") {
		t.Fatalf("DeleteRescuedIssueActor = %v, want an ActorHeldError for a launcher that is not connected", err)
	}
	g.requireKept(owner, paths, "a rescued delete of an actor with no launcher link")
}

// A delete that Agent Substrate stopped halfway leaves the actor in DELETING, perhaps with its
// volume, and the owner record intended deleted and not closed. The next DeleteRescuedIssueActor
// sends DeleteActor again, which finishes it, and closes the record. Once the record is closed the
// issue has no actor, and a call returns runtime.ErrNoActor, as for an issue that never had one.
//
// Control: a DeleteRescuedIssueActor that takes no live record as nothing to delete returns nil for
// the issue with neither.
func TestTheNextRescuedDeleteFinishesOneThatStoppedHalfway(t *testing.T) {
	t.Parallel()
	g, owner, paths := spawned(t)
	if err := g.ate.SetNodeError("local", status.Error(codes.Unavailable, "the node does not answer")); err != nil {
		t.Fatal(err)
	}
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err == nil || !strings.Contains(err.Error(), "the node does not answer") {
		t.Fatalf("DeleteRescuedIssueActor whose delete stopped halfway = %v, want that error", err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateDeleting {
		t.Fatalf("Agent Substrate's actor after the halfway delete = %+v (held %t), want it held in DELETING", actor, held)
	}
	if _, err := os.Stat(paths.Volume); err != nil {
		t.Fatalf("the volume of the actor in DELETING %s: %v, want it still there", paths.Volume, err)
	}
	if record, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || !live || !record.Deleting() {
		t.Fatalf("the record of %s after the halfway delete = %+v (live %t, %v), want it live and intended deleted", testIssue, record, live, err)
	}

	if err := g.ate.SetNodeError("local", nil); err != nil {
		t.Fatal(err)
	}
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("the next DeleteRescuedIssueActor = %v, want it to finish the delete", err)
	}
	g.requireDeleted(owner, paths, DeleteRescued)

	for _, issue := range []string{testIssue, "LEGION-999"} {
		if err := g.r.DeleteRescuedIssueActor(g.ctx, issue); !errors.Is(err, runtime.ErrNoActor) {
			t.Errorf("DeleteRescuedIssueActor(%s) with no actor and no volume = %v, want runtime.ErrNoActor", issue, err)
		}
	}
}

// A delete whose reply was lost after Agent Substrate committed it leaves the record intended
// deleted and the actor gone. The next DeleteRescuedIssueActor sends DeleteActor again, which
// answers NotFound for the record's UID; the call closes the record all the same, so the issue's
// next actor can be reserved.
//
// Control: a delete that leaves the record open when DeleteActor answers NotFound. The issue can
// then never have an actor again, since each reserve answers ErrOwnerDeleting.
func TestARescuedDeleteClosesTheRecordWhenDeleteActorFindsTheActorGone(t *testing.T) {
	t.Parallel()
	g, owner, paths := spawned(t)
	g.loseDelete.Store(true)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err == nil || !strings.Contains(err.Error(), "reply of DeleteActor was lost") {
		t.Fatalf("DeleteRescuedIssueActor whose delete lost its reply = %v, want that error", err)
	}
	if _, held := g.actorState(owner); held {
		t.Fatal("Agent Substrate still holds the actor whose delete committed")
	}
	if record, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || !live || !record.Deleting() {
		t.Fatalf("the record of %s after the lost reply = %+v (live %t, %v), want it live and intended deleted", testIssue, record, live, err)
	}
	if err := g.client.DeleteActor(g.ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}); !errors.Is(err, substrate.ErrGone) {
		t.Fatalf("DeleteActor of uid %s after the committed delete = %v, want NotFound (substrate.ErrGone)", owner.UID, err)
	}

	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("the next DeleteRescuedIssueActor, whose DeleteActor answers NotFound = %v, want it to close the record", err)
	}
	g.requireDeleted(owner, paths, DeleteRescued)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); !errors.Is(err, runtime.ErrNoActor) {
		t.Errorf("DeleteRescuedIssueActor(%s) after its record closed = %v, want runtime.ErrNoActor", testIssue, err)
	}

	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatalf("spawn of the issue's next actor = %v, want its record reserved and the actor started", err)
	}
	next := g.owner(testIssue)
	if next.UID == "" || next.UID == owner.UID || next.Deleting() {
		t.Fatalf("the issue's next record = %+v, want the live record of a new actor (the old uid was %s)", next, owner.UID)
	}
	if _, held := g.actorState(next); !held {
		t.Fatalf("Agent Substrate holds no actor of the issue's next record %+v", next)
	}
}

// A record whose CreateActor never answered, and whose name holds no actor, is closed by cleanup
// once no create of it can still commit; until then cleanup waits, and the record stays.
func TestCleanupClosesARecordWhoseActorWasNeverCreatedOnceNoCreateCanCommit(t *testing.T) {
	t.Parallel()
	var late atomic.Bool
	g := newRig(t, func(o *Options) {
		o.Now = func() time.Time {
			if late.Load() {
				return time.Now().Add(provisionBound + time.Minute)
			}
			return time.Now()
		}
	})
	reserved, _, err := g.owners.Reserve(g.ctx, Owner{Atespace: atespaceOf(testProject), Name: "legion-208-abcdefgh", Kind: OwnerIssue, Key: testIssue, Template: issueTemplate})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.CleanupTree(g.ctx, testTree); err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "can still commit") {
		t.Fatalf("CleanupTree of a fresh unbound record = %v, want a wait while its create can still commit", err)
	}
	if record, ok := g.owners.record(reserved.Name); !ok || record.closed {
		t.Fatalf("the fresh unbound record is %+v (found %t), want it live", record, ok)
	}
	late.Store(true)
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("CleanupTree = %v, want the unbound record closed", err)
	}
	if record, ok := g.owners.record(reserved.Name); !ok || !record.closed || record.UID != "" {
		t.Fatalf("the unbound record is %+v (found %t), want it closed with no UID", record, ok)
	}
}
