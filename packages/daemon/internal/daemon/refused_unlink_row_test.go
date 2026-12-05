package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tester's red test of INFRA-4730 at 19287708 (the implementer's deferral in implement handoff
// v9, deep-worker RefusedNamed: "An option row whose option moves no recorded issue has no moved
// list, so it never reaches settleMoved"). Decision 12 of dispatch://INFRA-4730: a refused status
// write the daemon already counted is undone; ruling
// dispatch://INFRA-4730/comment/efdda221-2d06-4e83-8a3a-9288833d3024 (m): a row that Dispatch
// refuses for good undoes the named issue's count, back to its status in Dispatch. The controller's
// backlog on LEGION-852 is counted while Dispatch shows in_progress, and Dispatch refuses its row
// for good: the record must stand at Dispatch's in_progress again, in Legion's work, whatever
// option the row carries. A plain row, and a row with children include that moves no recorded
// issue, are each undone at the head; one with children unlink is not.
func TestARowRefusedForGoodUndoesItsIssuesCountWhateverItsOption(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		option func(*record.StatusWrite)
	}{
		{"no option", func(*record.StatusWrite) {}},
		{"children include, no recorded child", func(w *record.StatusWrite) { w.IncludeChildren = true }},
		{"children unlink", func(w *record.StatusWrite) { w.UnlinkChildren = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-852"
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			seedRecord(t, pool, record.Issue{Key: key, Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100})
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
			write := record.OrdinaryStatusWrite("backlog", "in_progress", "")
			write.Controller = true
			tc.option(&write)
			row := queueStatusRow(t, pool, key, write, []intake.Handler{engine}, refusedForGood)
			row.run()
			got := recordOf(t, pool, records, key)
			t.Logf("%s, refused for good: the record of %s stands at %s %s, Dispatch %s", tc.name, key, got.Phase, got.Status, got.DispatchStatus)
			if !record.InLegionsWork(got) || got.Status != "in_progress" {
				t.Errorf("the controller's backlog on %s (%s), refused for good by Dispatch, left the record counted at %s while Dispatch shows %s: want it undone to in_progress, in Legion's work",
					key, tc.name, got.Status, got.DispatchStatus)
			}
		})
	}
}
