package daemon

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// TestTheBootAppliesAPersonsAnswerThatWaitedInDispatch boots the daemon through run over a root that waits on a
// person's answer to its question, while Dispatch holds the answer that the daemon missed while it was down. No event
// arrives after the boot, so only the boot can apply the answer: it ends the root's wait. Dispatch's task workflow
// shows the root open, labeled, in progress and eligible, so the admission admits the answered root and its work moves
// on: the daemon selects the root's default task plan.
func TestTheBootAppliesAPersonsAnswerThatWaitedInDispatch(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	r.cfg.AdmissionCap = 16
	key := r.key(1)
	r.caughtUpRoot(key, phase.AwaitingPerson, 1, &record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 6}}, 9)
	r.openQuestion(key, "ask-"+key, 6)
	r.storeQuiet(key, 7, 8)
	r.store(r.askAnswered(key, "ask-"+key, 9, busPerson))
	r.board.showWorkflow(key, dispatch.WorkflowSnapshot{Issue: key, Project: r.cfg.Project, Revision: 9, Open: true,
		Labeled: true, Status: "in_progress", Admission: dispatch.WorkflowAdmission{Eligible: true}})

	r.boot()
	testwait.Eventually(t, "the daemon's boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 1 })

	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return r.recorded(key).Awaiting == nil }) {
		t.Fatalf("a minute after the boot, with no event since, the root is %s; want the person's answer applied and the wait ended",
			waitShown(r.recorded(key)))
	}
	if !r.processedAs(catchUpSource, catchUpMark(key, 1, 9)) {
		t.Fatalf("processed_events holds no (%s, %s), want the boot's catch-up to have applied the answer", catchUpSource, catchUpMark(key, 1, 9))
	}
	testwait.Eventually(t, "the daemon's selection of the answered root's default task plan", func() bool {
		return slices.ContainsFunc(r.board.taskPlansOf(key), func(plan dispatch.TaskPlanWrite) bool { return plan.Source == "default" })
	})
}

// storeQuiet keeps in key's log a comment that asks nothing of anyone at each revision from first through last:
// Dispatch's log of an issue has no gap, and the daemon reads it from the revision it records through the one it is
// shown.
func (r *busRig) storeQuiet(key string, first, last int64) {
	r.t.Helper()
	for seq := first; seq <= last; seq++ {
		r.store(r.event(key, "comment.created", seq, busPerson, map[string]any{"id": fmt.Sprintf("quiet-%d", seq), "issue_key": key, "body": "Noted."}))
	}
}
