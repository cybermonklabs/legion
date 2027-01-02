package admit

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAPersonsApprovalOfAStoppedRootIsKeptForTheArchitectOfItsPersonsTodo: a person stops a running
// root with a move to backlog, approves the root's primary spec and then parks the root again, so the
// approval is older than the person's last status change. The approval writes no status, starts
// nothing and takes no slot: the root stays stopped at the same generation, and the approval is kept
// for the tree. Only the person's own todo runs the root again, as a new generation with no stop, and
// the architect that starts it is told of the kept approval.
func TestAPersonsApprovalOfAStoppedRootIsKeptForTheArchitectOfItsPersonsTodo(t *testing.T) {
	t.Parallel()
	const spec = "dispatch://" + ownerRoot + "/spec"
	rig := seedStopTree(t, nil)
	rig.personMove(ownerRoot, "backlog", true)
	settleOwedPasses(t, rig.pool, rig.admission)
	inTx(t, rig.pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(t.Context(), tx, record.DesignGate{Issue: ownerRoot, ArtifactID: "artifact-root", LatestVersion: 3,
			ApprovedVersion: new(2)}); err != nil {
			t.Fatalf("put the gate: %v", err)
		}
	})
	stopped := issue(t, rig.pool, ownerRoot)
	if stopped.StoppedBy != ownerRoot || stopped.Status != "backlog" {
		t.Fatalf("premise: the person's backlog left %s at %s stopped by %q, want it stopped by itself", ownerRoot, stopped.Status, stopped.StoppedBy)
	}
	approval := record.EventMark{Seq: rig.nextSeq(ownerRoot), At: fixedNow}
	parkedSince := approval.Seq + 1
	rig.personMoveAt(ownerRoot, "icebox", true, parkedSince)
	settleOwedPasses(t, rig.pool, rig.admission)
	parked := issue(t, rig.pool, ownerRoot)
	if parked.StoppedBy != ownerRoot || parked.Generation != stopped.Generation || parked.Status != "icebox" {
		t.Fatalf("premise: the person's icebox left %s at %s, generation %d, stopped by %q; want it at icebox, generation %d, stopped by itself",
			ownerRoot, parked.Status, parked.Generation, parked.StoppedBy, stopped.Generation)
	}
	priorSlots, priorStarts, priorEffects := slots(t, rig.pool), startsOf(t, rig.pool, ownerRoot), len(effects(t, rig.pool))

	view := &dispatch.Issue{Key: ownerRoot, Project: testProject, Title: parked.Title, Status: "icebox", Labels: []string{dispatch.LegionLabel},
		HandedOver: true, PrimaryArtifactID: "artifact-root", LastSeq: parkedSince}
	applyFact(t, rig.pool, rig.admission, "the-persons-approval", intake.DispatchArtifact{Key: ownerRoot, ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactApproved, Version: 3, Mark: approval, Actor: alice, Issue: view, StatusChangedSeq: parkedSince})
	settleOwedPasses(t, rig.pool, rig.admission)

	after := issue(t, rig.pool, ownerRoot)
	if after.StoppedBy != ownerRoot || after.Generation != stopped.Generation || after.Status != "icebox" {
		t.Fatalf("the person's approval left %s at %s, generation %d, stopped by %q; want it at icebox, generation %d, stopped by itself",
			ownerRoot, after.Status, after.Generation, after.StoppedBy, stopped.Generation)
	}
	if starts := startsOf(t, rig.pool, ownerRoot); !reflect.DeepEqual(starts, priorStarts) {
		t.Fatalf("the person's approval changed the starts of %s from %+v to %+v, want none", ownerRoot, priorStarts, starts)
	}
	if held := slots(t, rig.pool); !reflect.DeepEqual(held, priorSlots) {
		t.Fatalf("the person's approval changed the slots from %+v to %+v, want none", priorSlots, held)
	}
	for _, row := range effects(t, rig.pool)[priorEffects:] {
		if _, write := row.payload.(record.StatusWrite); write && row.issue == ownerRoot {
			t.Fatalf("the person's approval queued a status write of %s: %+v", ownerRoot, row.payload)
		}
		if start, ok := row.payload.(record.SuperviseRequest); ok && start.Op == "start" {
			t.Fatalf("the person's approval queued a start: %+v", start)
		}
	}
	inTx(t, rig.pool, func(tx pgx.Tx) {
		kept, err := record.NewStore().ParkedDecisions(t.Context(), tx, ownerRoot)
		if err != nil || len(kept) != 1 || kept[0].Ref != spec || kept[0].Decision != record.DecisionDesignApproved || kept[0].Actor != "user:alice" {
			t.Fatalf("kept decisions of the stopped %s = %+v, %v; want the approval of %s by user:alice", ownerRoot, kept, err, spec)
		}
	})

	rig.personMove(ownerRoot, "todo", true)
	settleOwedPasses(t, rig.pool, rig.admission)
	resumed := issue(t, rig.pool, ownerRoot)
	if resumed.StoppedBy != "" || resumed.Generation != stopped.Generation+1 {
		t.Fatalf("the person's todo left %s at generation %d stopped by %q, want generation %d with no stop",
			ownerRoot, resumed.Generation, resumed.StoppedBy, stopped.Generation+1)
	}
	var told bool
	for _, start := range architectStartRows(t, rig.pool) {
		if start.Tree == ownerRoot && start.Generation == resumed.Generation && start.Kept != nil {
			for _, decision := range start.Kept.Decisions {
				told = told || decision.Ref == spec && decision.Decision == record.DecisionDesignApproved && decision.Actor == "user:alice"
			}
		}
	}
	if !told {
		t.Fatalf("no architect start of the resumed %s names the kept approval of %s; starts %+v", ownerRoot, spec, architectStartRows(t, rig.pool))
	}
}
