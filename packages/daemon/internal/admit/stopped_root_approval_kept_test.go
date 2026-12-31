package admit

import (
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAPersonsApprovalOfAStoppedRootIsKeptForTheArchitectOfItsPersonsTodo: a person stops a
// running root with a move to backlog or to icebox, each on a root of its own, and then approves
// the root's primary spec. The approval writes no status, starts nothing and takes no slot: the
// root stays stopped at the same generation, and the approval is kept. Only the person's own todo
// runs the root again, as a new generation with no stop, and the architect that starts it is told
// of the kept approval.
func TestAPersonsApprovalOfAStoppedRootIsKeptForTheArchitectOfItsPersonsTodo(t *testing.T) {
	t.Parallel()
	const artifact = "artifact-root"
	for _, parked := range []string{"backlog", "icebox"} {
		t.Run(parked, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, nil)
			rig.mirrored = true
			rig.personMove(ownerRoot, parked, true)
			settleOwedPasses(t, rig.pool, rig.admission)
			inTx(t, rig.pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutGate(t.Context(), tx, record.DesignGate{Issue: ownerRoot, ArtifactID: artifact, LatestVersion: 3,
					ApprovedVersion: new(2)}); err != nil {
					t.Fatalf("put the gate: %v", err)
				}
			})
			stopped := issue(t, rig.pool, ownerRoot)
			if stopped.StoppedBy != ownerRoot || stopped.Status != parked {
				t.Fatalf("premise: the person's %s left %s at %s stopped by %q, want it stopped by itself", parked, ownerRoot, stopped.Status, stopped.StoppedBy)
			}
			priorSlots, priorStarts, priorEffects := slots(t, rig.pool), startsOf(t, rig.pool, ownerRoot), len(effects(t, rig.pool))

			approval := record.EventMark{Seq: rig.nextSeq(ownerRoot), At: fixedNow}
			view := &dispatch.Issue{Key: ownerRoot, Project: testProject, Title: stopped.Title, Status: parked, Labels: []string{dispatch.LegionLabel},
				HandedOver: true, PrimaryArtifactID: artifact}
			applyFact(t, rig.pool, rig.admission, "the-persons-approval", intake.DispatchArtifact{Key: ownerRoot, ArtifactID: artifact,
				Kind: intake.DispatchArtifactApproved, Version: 3, Mark: approval, Actor: alice, Issue: view})
			settleOwedPasses(t, rig.pool, rig.admission)

			got := issue(t, rig.pool, ownerRoot)
			if got.StoppedBy != ownerRoot || got.Generation != stopped.Generation || got.Status != parked {
				t.Fatalf("the person's approval left %s at %s, generation %d, stopped by %q; want it at %s, generation %d, stopped by itself",
					ownerRoot, got.Status, got.Generation, got.StoppedBy, parked, stopped.Generation)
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
			keptApproval := func(decision record.DecisionMark) bool {
				return decision.Decision == record.DecisionDesignApproved && decision.Seq == approval.Seq && decision.Artifact == artifact
			}
			inTx(t, rig.pool, func(tx pgx.Tx) {
				kept, err := record.NewStore().ParkedDecisions(t.Context(), tx, ownerRoot)
				if err != nil || len(kept) != 1 || !keptApproval(kept[0].Mark()) {
					t.Fatalf("kept decisions of the stopped %s = %+v, %v; want the approval at sequence %d", ownerRoot, kept, err, approval.Seq)
				}
			})

			rig.personMove(ownerRoot, parked, true)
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
					told = told || slices.ContainsFunc(start.Kept.Decisions, keptApproval)
				}
			}
			if !told {
				t.Fatalf("no architect start of the resumed %s names the kept approval at sequence %d; starts %+v", ownerRoot, approval.Seq, architectStartRows(t, rig.pool))
			}
		})
	}
}
