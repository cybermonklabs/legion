package admit

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAnAnswerOrTheControllersTodoLeavesAStoppedRootUntilItsPersonsTodo: a person stops a running
// root with a move to backlog or to icebox, each on a root of its own. A person's answer to an ask
// on the stopped root writes no status, starts nothing and takes no slot: the root stays stopped at
// the same generation, and the daemon keeps no copy of the answer, which Dispatch keeps for the
// root's next architect. The controller's own todo after that keeps the stop too. Only the person's
// own todo runs the root again, as a new generation with no stop, and the architect that starts it
// names no copy of the answer and is sent to Dispatch for it.
func TestAnAnswerOrTheControllersTodoLeavesAStoppedRootUntilItsPersonsTodo(t *testing.T) {
	t.Parallel()
	const ask = "ask-on-the-stopped-root"
	ref := "dispatch://" + ownerRoot + "/ask/" + ask
	for _, parked := range []string{"backlog", "icebox"} {
		t.Run(parked, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, nil)
			rig.mirrored = true
			rig.personMove(ownerRoot, parked, true)
			settleOwedPasses(t, rig.pool, rig.admission)
			stopped := issue(t, rig.pool, ownerRoot)
			if stopped.StoppedBy != ownerRoot || stopped.Status != parked {
				t.Fatalf("premise: the person's %s left %s at %s stopped by %q, want it stopped by itself", parked, ownerRoot, stopped.Status, stopped.StoppedBy)
			}
			priorSlots, priorStarts, priorEffects := slots(t, rig.pool), startsOf(t, rig.pool, ownerRoot), len(effects(t, rig.pool))
			requireStillStopped := func(t *testing.T, after string) {
				t.Helper()
				got := issue(t, rig.pool, ownerRoot)
				if got.StoppedBy != ownerRoot || got.Generation != stopped.Generation || got.Status != parked {
					t.Fatalf("%s left %s at %s, generation %d, stopped by %q; want it at %s, generation %d, stopped by itself",
						after, ownerRoot, got.Status, got.Generation, got.StoppedBy, parked, stopped.Generation)
				}
				if starts := startsOf(t, rig.pool, ownerRoot); !reflect.DeepEqual(starts, priorStarts) {
					t.Fatalf("%s changed the starts of %s from %+v to %+v, want none", after, ownerRoot, priorStarts, starts)
				}
				if held := slots(t, rig.pool); !reflect.DeepEqual(held, priorSlots) {
					t.Fatalf("%s changed the slots from %+v to %+v, want none", after, priorSlots, held)
				}
				for _, row := range effects(t, rig.pool)[priorEffects:] {
					if _, write := row.payload.(record.StatusWrite); write && row.issue == ownerRoot {
						t.Fatalf("%s queued a status write of %s: %+v", after, ownerRoot, row.payload)
					}
					if start, ok := row.payload.(record.SuperviseRequest); ok && start.Op == "start" {
						t.Fatalf("%s queued a start: %+v", after, start)
					}
				}
			}

			applyFact(t, rig.pool, rig.admission, "the-persons-answer", intake.DispatchAskClosed{Key: ownerRoot, Ask: ask, Kind: "question", State: "answered", Actor: alice})
			settleOwedPasses(t, rig.pool, rig.admission)
			requireStillStopped(t, "the person's answer")
			inTx(t, rig.pool, func(tx pgx.Tx) {
				kept, err := record.NewStore().ParkedDecisions(t.Context(), tx, ownerRoot)
				if err != nil || len(kept) != 0 {
					t.Fatalf("kept decisions of the stopped %s = %+v, %v; want none: Dispatch keeps the answer %s", ownerRoot, kept, err, ref)
				}
			})

			recorded := issue(t, rig.pool, ownerRoot)
			seq := rig.nextSeq(ownerRoot)
			rig.applyEvent(fmt.Sprintf("the-controllers-own-todo-%d", seq), intake.DispatchIssue{Key: ownerRoot, Seq: seq, Type: "issue.updated",
				Status: "todo", Title: recorded.Title, Rank: recorded.Rank, HandedOver: recorded.HandedOver, ResolvedRepo: recorded.Repo,
				ActorSession: "ses-controller", StatusRole: claim.RoleController, StatusChanged: true})
			settleOwedPasses(t, rig.pool, rig.admission)
			requireStillStopped(t, "the controller's own todo")

			rig.personMove(ownerRoot, parked, true)
			rig.personMove(ownerRoot, "todo", true)
			settleOwedPasses(t, rig.pool, rig.admission)
			resumed := issue(t, rig.pool, ownerRoot)
			if resumed.StoppedBy != "" || resumed.Generation != stopped.Generation+1 {
				t.Fatalf("the person's todo left %s at generation %d stopped by %q, want generation %d with no stop",
					ownerRoot, resumed.Generation, resumed.StoppedBy, stopped.Generation+1)
			}
			var starts []record.SuperviseRequest
			for _, start := range architectStartRows(t, rig.pool) {
				if start.Tree == ownerRoot && start.Generation == resumed.Generation {
					starts = append(starts, start)
				}
			}
			if len(starts) == 0 {
				t.Fatalf("no architect start of the resumed %s; starts %+v", ownerRoot, architectStartRows(t, rig.pool))
			}
			for _, start := range starts {
				if strings.Contains(start.Task, ref) || start.Kept != nil && len(start.Kept.Decisions) != 0 ||
					!strings.Contains(start.Task, "Read the tree's questions, answers and approvals in Dispatch before continuing.") {
					t.Fatalf("an architect start of the resumed %s = %+v; want it to name no copy of %s and to send its architect to Dispatch",
						ownerRoot, start, ref)
				}
			}
		})
	}
}
