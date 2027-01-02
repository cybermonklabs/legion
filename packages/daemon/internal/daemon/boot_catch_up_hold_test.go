package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// TestTheBootGivesNoSlotToARootItCatchesUpBeforeItsCatchUpEnds boots the daemon through run over a root that waits
// on a person who answered: the daemon applied the answer before it stopped, and Dispatch's log of the root runs on
// past what the daemon read. Dispatch's task workflow shows the root eligible, and the store keeps the delivery rank
// that places the root first, so the boot's admission pass can act on it. The boot's admission listing must hold the
// root for its catch-up, so at the end of the listing, before the catch-up reads Dispatch, the root holds no slot and
// no slot reservation, and the daemon selects no task plan for it. After the catch-up, the admission admits the root
// and selects its default task plan.
func TestTheBootGivesNoSlotToARootItCatchesUpBeforeItsCatchUpEnds(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	r.cfg.AdmissionCap = 16
	key := r.key(1)
	answered := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	r.caughtUpRoot(key, phase.AwaitingPerson, 1, &record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 6},
		AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-" + key}, 9)
	r.storeQuiet(key, 7, 9)
	r.board.showWorkflow(key, dispatch.WorkflowSnapshot{Issue: key, Project: r.cfg.Project, Revision: 9, Open: true,
		Labeled: true, Status: "in_progress", Admission: dispatch.WorkflowAdmission{Eligible: true}})
	seedFixtureRank(t, r.st.Pool(), r.cfg.Project, []string{key}, nil, []string{key})

	type listingEnd struct {
		slotted, reserved bool
		plans             []dispatch.TaskPlanWrite
		err               error
	}
	ended := make(chan listingEnd, 1)
	r.boot(func(o *overrides) {
		o.holdCatchUp = func(ctx context.Context) {
			var end listingEnd
			end.err = r.st.Pool().QueryRow(ctx, `select exists(select 1 from slots where issue = $1),
				exists(select 1 from admission_slot_reservations where issue = $1)`, key).Scan(&end.slotted, &end.reserved)
			end.plans = r.board.taskPlansOf(key)
			ended <- end
		}
	})
	end := testwait.Receive(t, "the boot to reach its catch-up", ended)
	if end.err != nil {
		t.Fatalf("read the slot of %s at the end of the boot's admission listing: %v", key, end.err)
	}
	if end.slotted || end.reserved || len(end.plans) != 0 {
		t.Fatalf("at the end of the boot's admission listing, before the catch-up read Dispatch, %s holds a slot = %t, a slot reservation = %t and task plans %v; want none: the boot holds every root it catches up until its catch-up ends",
			key, end.slotted, end.reserved, end.plans)
	}

	testwait.Eventually(t, "the daemon's selection of the caught-up root's default task plan", func() bool {
		return slices.ContainsFunc(r.board.taskPlansOf(key), func(plan dispatch.TaskPlanWrite) bool { return plan.Source == "default" })
	})
	if completions := r.catchUpCompletions(key); len(completions) == 0 {
		t.Fatalf("processed_events holds no catch-up completion of %s, want the boot's catch-up to have finished the root before its admission", key)
	}
}
