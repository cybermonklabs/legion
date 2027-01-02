package admit

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// reasonRow is one reason row of an issue as E6's (f4630431) rcReason read it in
// admit/readmit_carried_reasons_test.go: the generation that recorded it, its kind and result,
// who asked for it, the change that carries it, and whether it stands open.
type reasonRow struct {
	generation uint64
	kind       record.DefectKind
	result     string
	role       claim.Role
	carriedBy  uint64
	open       bool
}

func reasonRows(t *testing.T, pool *pgxpool.Pool, key string) []reasonRow {
	t.Helper()
	var rows []reasonRow
	inTx(t, pool, func(tx pgx.Tx) {
		defects, err := record.NewStore().Defects(t.Context(), tx, key)
		if err != nil {
			t.Fatalf("read the reasons of %s: %v", key, err)
		}
		for _, defect := range defects {
			rows = append(rows, reasonRow{generation: defect.Generation, kind: defect.Kind, result: defect.Result, role: defect.Role,
				carriedBy: defect.CarriedBy, open: defect.Open()})
		}
	})
	return rows
}

// heldStanding is E6's ncwStanding (admit/next_change_write_test.go:222-243): what a refused or
// kept move must leave exactly as it stood. The stop source is part of it here, since the moves
// these tests make are the ones a stop refuses.
type heldStanding struct {
	generation, nextChange uint64
	changes                int
	phase                  phase.Phase
	status                 string
	hold                   *record.Hold
	gates                  map[record.DesignStep]record.DesignGate
	stoppedBy              string
}

func heldStandingOf(t *testing.T, pool *pgxpool.Pool, key string) heldStanding {
	t.Helper()
	got := issue(t, pool, key)
	var gates map[record.DesignStep]record.DesignGate
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if gates, err = record.NewStore().GatesOf(t.Context(), tx, key); err != nil {
			t.Fatalf("read the gates of %s: %v", key, err)
		}
	})
	return heldStanding{generation: got.Generation, nextChange: got.NextChange, changes: got.NextChanges, phase: got.Phase, status: got.Status,
		hold: got.Hold, gates: gates, stoppedBy: got.StoppedBy}
}

func heldPhaseRows(t *testing.T, pool *pgxpool.Pool, key string) []record.PhaseRow {
	t.Helper()
	var rows []record.PhaseRow
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if rows, err = record.NewStore().Phases(t.Context(), tx, key); err != nil {
			t.Fatalf("read the phase rows of %s: %v", key, err)
		}
	})
	return rows
}

// Ported from E6 (f4630431) admit/merged_new_work_test.go:900-911, "a rank and a label edit at
// backlog confirm nothing". E6 ran it on never-merged work, whose merge-history class and the
// person's confirmation of it this tree does not have; what it guarded is the stop's own boundary
// here: after the controller's backlog, a person's edits that move no status are not the person's
// status move, so the controller's todo that follows them does not resume a root only a person may
// resume. A root is the subject because the controller's own todo legitimately resumes a non-root
// child (workflow.authorizedStoppedTodo).
//
// The last edit is the one that can impersonate a move here: Dispatch reports it with the status
// the controller's todo set and that move's sequence, under the person's name. It must not resume
// the root. Planting `|| fact.PersonActor != ""` into authorizedStoppedTodo's status-move test, or
// dropping `!recorded.Outdates(...)` from statusMoved, turns that step red.
func TestAPersonsRankAndLabelEditsDoNotStandForAStatusMoveOverTheControllersStop(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	rig.moveBy(ownerRoot, "backlog", true, "controller")
	stopped := issue(t, rig.pool, ownerRoot)
	if stopped.StoppedBy != ownerRoot || stopped.Phase != phase.Done || stopped.Status != "backlog" {
		t.Fatalf("premise: %s after the controller's backlog = %s/%s, stopped by %q; want done/backlog, stopped by itself",
			ownerRoot, stopped.Phase, stopped.Status, stopped.StoppedBy)
	}
	standing, phases := heldStandingOf(t, rig.pool, ownerRoot), heldPhaseRows(t, rig.pool, ownerRoot)
	priorSlots, priorStarts := slots(t, rig.pool), startsOf(t, rig.pool, ownerRoot)
	edit := func(id, status, rank string, labels []string, moveSeq int64) int64 {
		t.Helper()
		recorded := issue(t, rig.pool, ownerRoot)
		seq := recorded.LastDispatchSeq + 1
		rig.applyEvent(id, intake.DispatchIssue{Key: ownerRoot, ResolvedRepo: recorded.Repo, Seq: seq, Type: "issue.updated",
			Status: status, Title: recorded.Title, Rank: rank, Labels: labels, HandedOver: true, PersonActor: "smoke", StatusMoveSeq: moveSeq})
		return seq
	}
	held := func(after string, shown string, seq int64) {
		t.Helper()
		got := issue(t, rig.pool, ownerRoot)
		if now := heldStandingOf(t, rig.pool, ownerRoot); !reflect.DeepEqual(now, standing) {
			t.Fatalf("%s after %s = %+v, want the controller's stop as it stood, %+v", ownerRoot, after, now, standing)
		}
		if now := heldPhaseRows(t, rig.pool, ownerRoot); !reflect.DeepEqual(now, phases) {
			t.Fatalf("the phase rows of %s after %s = %+v, want them as they stood, %+v", ownerRoot, after, now, phases)
		}
		if !reflect.DeepEqual(slots(t, rig.pool), priorSlots) || !reflect.DeepEqual(startsOf(t, rig.pool, ownerRoot), priorStarts) {
			t.Fatalf("%s took a slot or a start after %s: slots %+v, starts %+v; want %+v and %+v", ownerRoot, after,
				slots(t, rig.pool), startsOf(t, rig.pool, ownerRoot), priorSlots, priorStarts)
		}
		if got.DispatchStatus != shown || got.LastDispatchSeq != seq {
			t.Fatalf("%s after %s records Dispatch's %s at %d, want %s at %d", ownerRoot, after, got.DispatchStatus, got.LastDispatchSeq, shown, seq)
		}
	}
	backlogMove := stopped.LastDispatchSeq
	held("a person's rank edit at backlog", "backlog", edit("rank-edit-at-backlog", "backlog", "C", nil, backlogMove))
	held("a person's label edit at backlog", "backlog",
		edit("label-edit-at-backlog", "backlog", "C", []string{dispatch.LegionLabel, "ops"}, backlogMove))
	rig.moveBy(ownerRoot, "todo", true, "controller")
	controllerTodo := issue(t, rig.pool, ownerRoot).LastDispatchSeq
	held("the controller's todo after the person's edits", "todo", controllerTodo)
	held("a person's rank edit that carries the controller's move to todo", "todo",
		edit("rank-edit-at-todo", "todo", "D", []string{dispatch.LegionLabel, "ops"}, controllerTodo))

	rig.personMove(ownerRoot, "backlog", true)
	rig.personMove(ownerRoot, "todo", true)
	if resumed := issue(t, rig.pool, ownerRoot); resumed.StoppedBy != "" || resumed.Generation != stopped.Generation+1 || resumed.Phase == phase.Done {
		t.Fatalf("control: %s after its person's own backlog and todo = %s at generation %d, stopped by %q; want it resumed at generation %d",
			ownerRoot, resumed.Phase, resumed.Generation, resumed.StoppedBy, stopped.Generation+1)
	}
}

// Ported from E6 (f4630431) admit/next_change_write_test.go:381-499,
// TestTodoFactsWithoutWriteIDsKeepOrStartWorkWithoutMatchingTheNextChangeWrite: a todo of an
// issue on its change keeps the exact standing and phase rows, both where the change runs (a
// running child keeps it) and where a stop refuses the move (a daemon todo of a stopped root),
// and the refused move queues nothing, takes no slot and starts nothing.
//
// E6 ran each case twice, with and without an open status_write_ids identity of the next change's
// todo row, and required the move not to match it. That mechanism is not in this tree: no product
// code reads or writes status_write_ids, intake.DispatchIssue carries no write ID, and there is no
// next-change todo row (record.NextChangeStatusRow) to identify. The two conditions the boundary
// still has are the daemon's todo with no asker and the same todo settled as the controller's own
// write (Requester controller with its move sequence, what intake's own-write asker settles); the
// stop must refuse both alike. E6's kept outcome also queued a reassert row
// (record.ReassertStatusWrite), which this tree does not have, so kept rows are not counted.
// E6's "hand-over" row is TestAStoppedChildIgnoresLingerHandoverUntilItsOwnTodo, and its
// "person-handover" row is the resume in TestAStoppedRootsOpenChangeDoesNotReturnOnAnUnauthorizedTodo.
func TestATodoOfAnIssueOnItsChangeKeepsItsStandingAndPhaseRowsWhetherItRunsOrAStopRefusesIt(t *testing.T) {
	t.Parallel()
	onChange := func(key string) func(map[string]*record.Issue) {
		return func(issues map[string]*record.Issue) {
			on := issues[key]
			on.Generation, on.NextChange, on.NextChanges = 2, 2, 1
		}
	}
	todo := func(r *ownerRig, key string, patch func(*intake.DispatchIssue)) int64 {
		r.t.Helper()
		recorded := issue(r.t, r.pool, key)
		fact := intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: recorded.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo",
			Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent), HandedOver: recorded.HandedOver}
		patch(&fact)
		r.applyEvent(fmt.Sprintf("%s-%d-todo", key, fact.Seq), fact)
		return fact.Seq
	}
	unowned := func(f *intake.DispatchIssue) { f.DaemonActor, f.StatusChanged = true, true }
	controller := func(f *intake.DispatchIssue) {
		f.DaemonActor, f.Requester, f.StatusMoveSeq = true, claim.RoleController, f.Seq
	}
	architect := func(f *intake.DispatchIssue) {
		f.DaemonActor, f.Requester, f.StatusMoveSeq = true, claim.RoleArchitect, f.Seq
	}
	person := func(f *intake.DispatchIssue) { f.PersonActor, f.StatusChanged = "smoke", true }
	for _, tc := range []struct {
		name    string
		key     string
		stopped bool
		patch   func(*intake.DispatchIssue)
	}{
		{name: "a daemon todo of a stopped root, with no asker", key: ownerRoot, stopped: true, patch: unowned},
		{name: "a daemon todo of a stopped root, settled as the controller's write", key: ownerRoot, stopped: true, patch: controller},
		{name: "a person's todo of a running child", key: ownerChild, patch: person},
		{name: "the controller's todo of a running child", key: ownerChild, patch: controller},
		{name: "an architect's rerun of a running child", key: ownerChild, patch: architect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, onChange(tc.key))
			if tc.stopped {
				rig.personMove(tc.key, "backlog", true)
				if got := issue(t, rig.pool, tc.key); got.StoppedBy != tc.key || got.Phase != phase.Done || got.NextChange != 2 {
					t.Fatalf("premise: %s after the person's backlog = %s on change %d, stopped by %q; want its change 2 stopped by itself",
						tc.key, got.Phase, got.NextChange, got.StoppedBy)
				}
			} else if got := issue(t, rig.pool, tc.key); got.StoppedBy != "" || !record.OnNextChange(got) || got.Phase != phase.Implementing {
				t.Fatalf("premise: %s = %s on change %d of generation %d, stopped by %q; want it running its change 2", tc.key, got.Phase,
					got.NextChange, got.Generation, got.StoppedBy)
			}
			standing, phases := heldStandingOf(t, rig.pool, tc.key), heldPhaseRows(t, rig.pool, tc.key)
			priorSlots, priorStarts, queued := slots(t, rig.pool), startsOf(t, rig.pool, tc.key), rowsFor(effects(t, rig.pool), tc.key)

			seq := todo(rig, tc.key, tc.patch)

			if after := heldStandingOf(t, rig.pool, tc.key); !reflect.DeepEqual(after, standing) {
				t.Fatalf("%s after the move = %+v, want it on its change as it stood, %+v", tc.key, after, standing)
			}
			if after := heldPhaseRows(t, rig.pool, tc.key); !reflect.DeepEqual(after, phases) {
				t.Fatalf("the phase rows of %s after the move = %+v, want them as they stood, %+v", tc.key, after, phases)
			}
			if got := issue(t, rig.pool, tc.key); got.DispatchStatus != "todo" || got.LastDispatchSeq != seq {
				t.Fatalf("%s records Dispatch's %s at %d after the move, want todo at %d", tc.key, got.DispatchStatus, got.LastDispatchSeq, seq)
			}
			if after := slots(t, rig.pool); !reflect.DeepEqual(after, priorSlots) {
				t.Fatalf("the move changed slots from %+v to %+v", priorSlots, after)
			}
			if after := startsOf(t, rig.pool, tc.key); !reflect.DeepEqual(after, priorStarts) {
				t.Fatalf("the move changed the starts of %s from %+v to %+v", tc.key, priorStarts, after)
			}
			if tc.stopped {
				if after := rowsFor(effects(t, rig.pool), tc.key); !reflect.DeepEqual(after, queued) {
					t.Fatalf("the effects of %s after a refused daemon todo = %+v, want them as they stood, %+v", tc.key, after, queued)
				}
			}
		})
	}
}
