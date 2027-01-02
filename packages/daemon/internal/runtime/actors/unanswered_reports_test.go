package actors

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// UnansweredReports reads the count of reports without an answer that the locator's role
// launcher told, as a pod's launcher tells it, so that an ended task launch whose reports
// Dispatch has not answered stays open. A launcher that is not connected in an actor that stands
// is unknown; once the actor's record is closed, nobody sends what its volume held, so the count
// is known as none. Before the runtime has read the owner records, as it does at the daemon's
// start, an actor it does not know is unknown, and after, known as none. The control is an actor
// runtime with no UnansweredReports: the runtime is then no runtime.UnansweredReportReader, and the
// test fails there.
func TestUnansweredReportsReadTheRoleLaunchersToldCount(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	reader, ok := any(g.r).(runtime.UnansweredReportReader)
	if !ok {
		t.Fatal("the actor runtime is no runtime.UnansweredReportReader")
	}
	stranger := runtime.Locator{Runtime: runtime.RuntimeActors, Claim: g.claimOf(otherIssue, claim.Agent(claim.RoleArchitect)),
		Actor: &runtime.ActorLocator{Atespace: "legion-legion", Name: "legion-209-none", UID: "uid-of-no-record", Role: claim.RoleArchitect, RoleGeneration: 1}}
	if count, known := reader.UnansweredReports(stranger); count != 0 || known {
		t.Errorf("an actor the runtime does not know, before it read the records = (%d, %t), want unknown", count, known)
	}

	spec := g.spec(testIssue, claim.RoleArchitect, 1)
	g.mu.Lock()
	g.answer = func(token claim.Token, command shimwire.Frame) ([]shimwire.Frame, bool) {
		start, ok := command.(shimwire.LauncherStart)
		if token != spec.Claim || !ok {
			return nil, false
		}
		return []shimwire.Frame{
			shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation},
			shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: start.Generation, PID: 42}, UnansweredReports: 2},
		}, true
	}
	g.mu.Unlock()
	loc, err := g.r.Spawn(g.ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool {
		count, known := reader.UnansweredReports(loc)
		return count == 2 && known
	}) {
		count, known := reader.UnansweredReports(loc)
		t.Fatalf("a connected launcher that told 2 unanswered reports = (%d, %t), want (2, true)", count, known)
	}

	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	if err := g.r.loadOwners(g.ctx); err != nil {
		t.Fatal(err)
	}
	g.r.dropLinks(owner.UID)
	if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool {
		_, connected := g.r.launchers.State(loc.Claim, owner.UID)
		return !connected
	}) {
		t.Fatal("the role's launcher stayed connected after its links were dropped")
	}
	if count, known := reader.UnansweredReports(loc); count != 0 || known {
		t.Errorf("a launcher that is not connected in an actor that stands = (%d, %t), want unknown", count, known)
	}

	if _, err := g.owners.MarkDeleting(g.ctx, owner.UID, owner.Revision, DeleteRescued); err != nil {
		t.Fatal(err)
	}
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("the rescued delete of the actor intended deleted = %v", err)
	}
	if count, known := reader.UnansweredReports(loc); count != 0 || !known {
		t.Errorf("the launcher of an actor whose record is closed = (%d, %t), want known as none", count, known)
	}
	if count, known := reader.UnansweredReports(stranger); count != 0 || !known {
		t.Errorf("an actor no record names, once the runtime read the records = (%d, %t), want known as none", count, known)
	}
}
