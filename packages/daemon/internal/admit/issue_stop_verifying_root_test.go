package admit

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The controller writes a root's status in Dispatch under its own authority: the daemon no longer
// takes that write (retired-status-routes 20261228084415 removed POST /legion/v1/issues/status and
// its 409 ROOT_STOPPED). The controller's own backlog of a root in verifying parks the root in
// verifying, stopped by itself. Its own todo after that is taken from the event and keeps the stop:
// only the root's own person runs a stopped root again (workflow.TodoMoveClearsStop), so the root
// stays parked at the same generation and nothing starts or takes a slot.
func TestTheControllersOwnTodoOfAVerifyingRootItParkedKeepsTheStop(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, func(issues map[string]*record.Issue) {
		issues[ownerRoot] = ownedMember(ownerRoot, "", "A", phase.Verifying, "testing")
	})
	rig.mirrored = true
	controllersOwn := func(status string) int64 {
		t.Helper()
		recorded := issue(t, rig.pool, ownerRoot)
		seq := recorded.LastDispatchSeq + 1
		rig.applyEvent(fmt.Sprintf("the-controllers-own-%s-%d", status, seq), intake.DispatchIssue{Key: ownerRoot, Seq: seq, Type: "issue.updated",
			Status: status, Title: recorded.Title, Rank: recorded.Rank, HandedOver: recorded.HandedOver, ResolvedRepo: recorded.Repo,
			ActorSession: "ses-controller", StatusRole: claim.RoleController, StatusChanged: true})
		return seq
	}
	controllersOwn("backlog")
	settleOwedPasses(t, rig.pool, rig.admission)
	parked := issue(t, rig.pool, ownerRoot)
	if parked.StoppedBy != ownerRoot || parked.Phase != phase.Verifying || parked.Status != "backlog" || !record.VerificationParked(parked) {
		t.Fatalf("premise: the controller's own backlog left %s at %s/%s stopped by %q; want it parked in verifying at backlog, stopped by itself",
			ownerRoot, parked.Phase, parked.Status, parked.StoppedBy)
	}
	priorSlots, priorStarts := slots(t, rig.pool), startsOf(t, rig.pool, ownerRoot)
	todo := controllersOwn("todo")
	settleOwedPasses(t, rig.pool, rig.admission)
	got := issue(t, rig.pool, ownerRoot)
	if got.DispatchStatus != "todo" || got.LastDispatchSeq != todo {
		t.Fatalf("the controller's own todo at %d left %s showing %s at %d; want the todo taken from its event, so the checks below read a move the daemon saw",
			todo, ownerRoot, got.DispatchStatus, got.LastDispatchSeq)
	}
	if got.StoppedBy != ownerRoot || got.Phase != phase.Verifying || got.Status != "backlog" || got.Generation != parked.Generation {
		t.Fatalf("the controller's own todo left %s at %s/%s, generation %d, stopped by %q; want it parked in verifying at backlog, generation %d, stopped by %s",
			ownerRoot, got.Phase, got.Status, got.Generation, got.StoppedBy, parked.Generation, ownerRoot)
	}
	if after := startsOf(t, rig.pool, ownerRoot); !reflect.DeepEqual(after, priorStarts) || !reflect.DeepEqual(slots(t, rig.pool), priorSlots) {
		t.Fatalf("the controller's own todo of the stopped root changed its starts from %+v to %+v or the slots from %+v to %+v; want nothing resumed",
			priorStarts, after, priorSlots, slots(t, rig.pool))
	}
}
