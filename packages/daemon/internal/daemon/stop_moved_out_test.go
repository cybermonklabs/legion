package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

const (
	smoMoved = "LEGION-544"
	smoRoot  = "LEGION-545"
)

// TestAFormerParentsStopDoesNotTakeWorkThatMovedOutBeforeTheStop is review round 4b's blocker 7
// (R67): smoMoved runs in gcParent's tree in its first generation, with its claim and an open flow
// run, and this daemon's records keep it beneath gcParent. In Dispatch it moves beneath smoRoot,
// another root, and that move does not reach the daemon. A person then moves gcParent to backlog,
// and the move reaches the issue worker. Where smoMoved left before the stop, Dispatch sent it no
// notice, so the stop must leave it as it runs: no stop mark, no stop fence of gcParent, its flow run
// and claim kept, and no request that ends its session. gcSibling, which stayed beneath gcParent,
// ends stopped. Where smoMoved left after the stop, Dispatch's fan-out reached it at the stop, and
// its own notice holds it: the control.
func TestAFormerParentsStopDoesNotTakeWorkThatMovedOutBeforeTheStop(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{true, false} {
		when := "after"
		if before {
			when = "before"
		}
		t.Run("moved out "+when+" the stop", func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
			r.queue.work.dispatch = sjsBoard{r.board}
			r.runningMember(smoMoved, gcParent, "Y9")
			r.board.put(smoRoot, "in_progress", "", true)
			for _, key := range []string{gcSibling, smoMoved} {
				if _, err := r.pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
					values ('LEGION', $1, now(), 'admission')`, key); err != nil {
					t.Fatalf("open the flow run of %s: %v", key, err)
				}
			}
			if before {
				r.board.reparent(smoMoved, smoRoot)
			}
			r.board.setStatus(gcParent, "backlog")
			move := r.board.store(gcParent, "issue.updated", gcPerson, map[string]any{"key": gcParent, "title": gcParent,
				"status": "backlog", "rank": "T", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo,
				"changed": []string{"status"}})
			hints := []intake.IssueHint{move}
			if !before {
				hints = append(hints, r.notices(gcPerson, "backlog", move.Revision, smoMoved)...)
				r.board.reparent(smoMoved, smoRoot)
			}
			r.readAll(hints)
			stage := "after the stop of " + gcParent + ", which " + smoMoved + " left " + when + " it committed"
			if before {
				r.requireUntouched(stage, smoMoved, "")
				if ends := r.sessionEnds(smoMoved, 0); ends != 0 {
					t.Errorf("%s: %d requests end the session of %s; want none", stage, ends, smoMoved)
				}
				if seen, found := r.stopsSeen(smoMoved)[gcParent]; found {
					t.Errorf("%s: %s holds the stop fence of %s at %d; want none", stage, smoMoved, gcParent, seen.BySeq)
				}
				if open := r.openFlowRuns(smoMoved); open != 1 {
					t.Errorf("%s: %s has %d open flow runs, want its one run kept", stage, smoMoved, open)
				}
			} else if got := readIssue(t, r.pool, smoMoved); got == nil || got.StoppedBy != gcParent {
				t.Errorf("%s: %s stands as %+v; want it stopped by %s", stage, smoMoved, got, gcParent)
			}
			if got := readIssue(t, r.pool, gcSibling); got == nil || got.StoppedBy != gcParent {
				t.Errorf("%s: %s, beneath %s when the stop committed, stands as %+v; want it stopped by %s", stage, gcSibling, gcParent, got, gcParent)
			}
			if open := r.openFlowRuns(gcSibling); open != 0 {
				t.Errorf("%s: %s has %d open flow runs; want its run ended", stage, gcSibling, open)
			}
			if ends := r.sessionEnds(gcSibling, 0); ends == 0 {
				t.Errorf("%s: no request ends the session of %s; want its session ended", stage, gcSibling)
			}
		})
	}
}
