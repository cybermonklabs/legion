package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The order proofs of the retro row of TestPendingBasisWaitsOnTheAncestorRequest. P stands at
// accepting with its open child R, whose spec step waits on P's approval request; P's sign-off is
// refused because R is a real open Dispatch child; the person moves P to retro on Dispatch's board. The settle of that move
// queues R's seed, and the admission pass the move owes, which the timed owed pass
// (intake.OwedPass) runs at most one rest later, queues P's status write in a transaction of its
// own. The outbox runs the two rows in no fixed order:
//
// The live cases complete P's planner step after the person's move. R is still open, so the
// default task holds its next start and writes in_progress. The boot cases and the controller
// tick start from a saved default-task wait: there is no new start boundary, and status repair
// writes in_progress instead.
//
// The registration's original seed reads P in_progress. Each case holds another read of that
// registration: the restart queues it in the downtime case, and the other cases enqueue it
// before the person's event can end the wait without queuing a seed of its own. The outbox hold
// ensures the read runs on the chosen side of the status write.
//
// A retry run after the status write reads P back in_progress, which can duplicate the
// registration's first read and change nothing. In the tick and boot repair cases there is no
// transition into awaiting_children to end the wait through endsAcceptedBases. Removing both
// the end at the person's event and the repair's protection for a queued seed strands R; the
// cases with the repair first then fail at the verdict after the seed, not at a missing write.

// refuseSignOff writes P into accepting and applies its architect's sign-off with R still open.
// The child refusal leaves P accepting and R waiting on the approval request.
func (r *personHandoverRig) refuseSignOff(run pendingRun) {
	t := r.t
	t.Helper()
	r.moveRecord(run.parent.Key, phase.Accepting)
	// The sign-off names P's architect, P's generation and the run of the step P stands in, as the
	// route reads them (api's signOff).
	var entry record.StepEntry
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = openStepNow(ctx, tx, record.NewStore(), run.parent.Key)
		return err
	}); err != nil {
		t.Fatalf("read the run of the step %s stands in: %v", run.parent.Key, err)
	}
	refused := r.applyAsTheDaemon("api", "sign-off-"+run.parent.Key, intake.SignOff{Issue: run.parent.Key,
		By: r.architectToken(run.parent.Key), Generation: r.record(run.parent.Key).Generation, Entry: entry})
	if refused.Refusal == nil || refused.Refusal.Code != "SIGNOFF_CHILD_OPEN" || !strings.Contains(refused.Refusal.Message, run.root.Key) {
		t.Fatalf("the sign-off of %s with the open child %s = %+v, want SIGNOFF_CHILD_OPEN naming the child", run.parent.Key, run.root.Key, refused.Refusal)
	}
	if standing := r.record(run.parent.Key).Phase; standing != phase.Accepting {
		t.Fatalf("%s stands at %s after its refused sign-off, want accepting: the daemon does not record it in retro", run.parent.Key, standing)
	}
	r.pendingRegistered(run.basisRun, run.ask, phase.Admitted)
	t.Logf("the sign-off of %s was refused while %s waits on its request: %s", run.parent.Key, run.root.Key, refused.Refusal.Message)
}

// retroWorld boots a rig whose outbox holds what held holds, and builds one pending run in it: R's
// spec step registered on P's open approval request, P at accepting after its refused sign-off,
// and none of either issue's Dispatch rows left in the outbox.
func retroWorld(t *testing.T, held *outboxHold, names []string) (*personHandoverRig, pendingRun) {
	t.Helper()
	r := newPersonHandoverRig(t, 16)
	r.tune = func(o *overrides) { o.holdOutbox = held.holds }
	r.boot()
	// The record of what the daemon writes to the outbox (writtenNotices, which pendingEnded reads)
	// starts before any issue of the proof exists, and stays on the database across a boot.
	recordOutboxWrites(t, r.pool)
	run := r.pendingWorld(names, pendingOptions{place: ancestorLive})
	r.registerOn(run.basisRun)
	r.pendingRegistered(run.basisRun, run.ask, phase.Admitted)
	r.dispatchRowsDone(run.root.Key)
	r.refuseSignOff(run)
	r.dispatchRowsDone(run.root.Key)
	r.dispatchRowsDone(run.parent.Key)
	return r, run
}

// queuePendingBasisRetry leaves a second read of the same registration in the outbox. It
// carries the real registration's identity, so a read of the same facts is still a duplicate.
func (r *personHandoverRig) queuePendingBasisRetry(held *outboxHold, run pendingRun) {
	t := r.t
	t.Helper()
	key := run.root.Key
	gate := r.gates(key)[record.DesignStepSpec]
	if !gate.PendingOnBasis() || gate.Basis.Pending.Ask != run.ask {
		t.Fatalf("%s has no pending registration on %s to retry: %+v", key, run.ask, gate)
	}
	held.hold(key, record.OutboxKindPendingBasisSeed)
	row, err := record.NewOutboxRow(key, record.PendingBasisSeedOf(gate, r.record(key).Generation), time.Now().UTC())
	if err != nil {
		t.Fatalf("build a pending-basis retry for %s: %v", key, err)
	}
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the pending-basis retry for %s: %v", key, err)
	}
}

func (r *personHandoverRig) releaseBasisRetry(held *outboxHold, key string) {
	t := r.t
	t.Helper()
	if rows := r.outboxCount(key, record.OutboxKindPendingBasisSeed); rows == 0 {
		t.Fatalf("no pending-basis seed of %s was held, so this run proves no order", key)
	}
	held.release(key)
	testwait.Eventually(t, "the held pending-basis seed of "+key+" to run", func() bool {
		return r.outboxCount(key, record.OutboxKindPendingBasisSeed) == 0
	})
}

// personMovesParentToRetro waits for the real Dispatch event as well as the board change.
func (r *personHandoverRig) personMovesParentToRetro(key string) {
	r.t.Helper()
	r.setStatus(key, "retro")
	r.applied(r.newestEvent(key, "issue.updated", func(e scratchEvent) bool { return e.status() == "retro" }))
}

// seedRanAfterStatusWrite releases R's held pending-basis seeds once P's status rows are done, and
// judges the wait once the seeds have run. The end names nobody as its actor: P's leave of R1's
// first condition is no act of a person on R's basis (workflow's judgeBasisRead and
// endPendingOnLeave).
func (r *personHandoverRig) seedRanAfterStatusWrite(held *outboxHold, run pendingRun) {
	t := r.t
	t.Helper()
	const shown = "in_progress"
	testwait.Eventually(t, "Dispatch to show "+run.parent.Key+" back in "+shown+" with no status writes left", func() bool {
		return r.issue(run.parent.Key).Status == shown && r.outboxCount(run.parent.Key, record.OutboxKindDispatchStatus) == 0
	})
	t.Logf("with the pending-basis seed of %s held, Dispatch shows %s back in %s", run.root.Key, run.parent.Key, shown)
	// The daemon applies the event of its own write too, so its copy of Dispatch and its record
	// both show P's new status before the seeds read: a seed that read the daemon's store first
	// cannot find P retro there by arriving before the echo.
	r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == shown }))
	r.releaseBasisRetry(held, run.root.Key)
	r.waitEndedAfterTheSeed(run, shown)
	r.pendingEnded(run.basisRun, run.ask, "", phase.Admitted)
}

// waitEndedAfterTheSeed reads the state once, after R's seeds have run, and fails if R still
// waits, saying what it read: what Dispatch showed for P when the seeds were released, the step's
// status, and how many of the outbox's duplicate-read lines name R's seeds. A seed's fact and the
// end of the wait are one transaction, so nothing later would end it.
func (r *personHandoverRig) waitEndedAfterTheSeed(run pendingRun, shown string) {
	t := r.t
	t.Helper()
	state, body := settled(t, r.d, "answer its state", func(_ api.State) bool { return true })
	if step := stepOf(state, run.root.Key); step.Status == api.GatedStepPendingOnBasis || step.Status == api.GatedStepUnregistered {
		const duplicate = "outbox pending-basis seed read what an earlier read of the same wait found, so its fact is a duplicate and changes nothing"
		duplicates := 0
		for _, line := range loggedLines(t, r.logs.String(), duplicate) {
			if line["msg"] == duplicate && line["issue"] == run.root.Key {
				duplicates++
			}
		}
		t.Fatalf("%s still waits on %s (step %s) after its held pending-basis seeds ran; Dispatch showed %s %s when they were released, "+
			"and the daemon logged %d duplicate reads of %s's seeds\nstate %s",
			run.root.Key, run.ask, step.Status, run.parent.Key, shown, duplicates, run.root.Key, body)
	}
}

// A person's retro ends the wait when R's pending-basis seed runs after P's status write: the
// outbox holds the seed until P's status rows are done.
//
//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroEndsTheWaitWhenTheSeedRunsAfterPsStatusWrite(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Compost bay thermometer", "Allotment soil stewardship"})
	r.moveRecord(run.parent.Key, phase.Planning)
	r.queuePendingBasisRetry(held, run)
	r.personMovesParentToRetro(run.parent.Key)
	r.finishBasisPlanning(run.parent.Key, run.root.Key)
	r.seedRanAfterStatusWrite(held, run)
	t.Logf("the person's retro of %s ended the wait of %s with the seed run after %s's status rows", run.parent.Key, run.root.Key, run.parent.Key)
}

// A person's retro ends the wait when R's pending-basis seed runs before P's status write: the
// outbox holds P's status write until the wait ended.
//
//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroEndsTheWaitWhenTheSeedRunsBeforePsStatusWrite(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Beehive scale logger", "Rooftop pollinator gardens"})
	r.moveRecord(run.parent.Key, phase.Planning)
	r.queuePendingBasisRetry(held, run)
	held.hold(run.parent.Key, record.OutboxKindDispatchStatus)
	r.personMovesParentToRetro(run.parent.Key)
	r.finishBasisPlanning(run.parent.Key, run.root.Key)
	if rows := r.outboxCount(run.parent.Key, record.OutboxKindDispatchStatus); rows == 0 {
		t.Fatalf("the outbox holds no status row of %s before the seed of %s runs: there is no status write to hold", run.parent.Key, run.root.Key)
	}
	r.releaseBasisRetry(held, run.root.Key)
	if shown := r.issue(run.parent.Key).Status; shown != "retro" {
		t.Fatalf("Dispatch showed %s at %s after its held seed ran, want retro before the status write", run.parent.Key, shown)
	}
	r.pendingEnded(run.basisRun, run.ask, "", phase.Admitted)
	held.release(run.parent.Key)
	r.dispatchRowsDone(run.parent.Key)
	if shown := r.issue(run.parent.Key).Status; shown != "in_progress" {
		t.Fatalf("Dispatch showed %s at %s after its status row ran, want in_progress", run.parent.Key, shown)
	}
	t.Logf("the person's retro of %s ended the wait of %s with %s's status write held; Dispatch shows %s %s once it ran",
		run.parent.Key, run.root.Key, run.parent.Key, run.parent.Key, r.issue(run.parent.Key).Status)
}

// bootFacts counts the boot facts the daemon has applied (workflowRuntime.booted), so a proof can
// tell the boot's status repair has run.
func (r *personHandoverRig) bootFacts() int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`).Scan(&count); err != nil {
		r.t.Fatalf("count the boot facts: %v", err)
	}
	return count
}

// A person's retro given while no daemon runs ends the wait after the boot. P already has
// a saved default-task wait; the seed queued at boot stays held until the status repair runs.
//
//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroWhileTheDaemonIsDownEndsTheWaitAfterTheBoot(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Lighthouse lamp rotator", "Coastal navigation heritage"})
	r.awaitChildrenByHand(run.parent.Key, run.root.Key)
	booted := r.bootFacts()
	r.d.stop()
	r.setStatus(run.parent.Key, "retro")
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "retro" }))
	testwait.Eventually(t, "the daemon to apply its boot fact", func() bool { return r.bootFacts() == booted+1 })
	testwait.Eventually(t, "the boot to queue the pending-basis seed of "+run.root.Key, func() bool {
		return r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed) > 0
	})
	// Boot repair and replay run independently. If repair ran while the seed still
	// protected the wait, the next controller tick can repair the status after the event.
	r.applyAsTheDaemon("controller", "tick-after-downtime-"+run.parent.Key, intake.ControllerTick{})
	r.seedRanAfterStatusWrite(held, run)
	t.Logf("the person's retro of %s, given while no daemon ran, ended the wait of %s after the boot", run.parent.Key, run.root.Key)
}

// awaitChildrenByHand seeds a saved default-task wait for the start of accepting. This puts
// status repair, not another workflow transition, in charge of correcting a later retro.
func (r *personHandoverRig) awaitChildrenByHand(key, child string) {
	t := r.t
	t.Helper()
	r.dispatchRowsDone(key)
	r.quiet(key)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the record of %s: %v", key, err)
		}
		issue.Status = "in_progress"
		issue.SetChildrenWait(&record.ChildrenWait{Start: phase.Accepting, Task: "The accepting work of " + key + ", held.",
			Reason: key + " waits on its open child " + child + ".", Since: time.Now().UTC(), Children: []string{child}})
		_, err = seedIssueAt(ctx, tx, records, *issue, phase.AwaitingChildren)
		return err
	}); err != nil {
		t.Fatalf("record %s in awaiting_children: %v", key, err)
	}
}

// retroOnAWaitingParent puts P in awaiting_children by hand, holds R's pending-basis seeds, and has
// the running daemon apply the person's retro on P, which writes no status of its own there.
func (r *personHandoverRig) retroOnAWaitingParent(held *outboxHold, run pendingRun) {
	r.t.Helper()
	r.awaitChildrenByHand(run.parent.Key, run.root.Key)
	r.queuePendingBasisRetry(held, run)
	r.personMovesParentToRetro(run.parent.Key)
}

// A person's retro on a parent already awaiting its children ends the wait of its child's step
// before the status repair's tick writes the parent's phase status over the retro (workflow's
// statusRepairTick and correctStatuses): R's seeds are held until that write has landed and its
// echo is applied. With the end at the event and the repair's wait on a queued seed taken out (the
// control named above) R stays waiting: the seed reads P back in in_progress, what the
// registration's seed read.
//
//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroOnAWaitingParentEndsTheWaitBeforeTheStatusRepairsTick(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Weir gauge logger", "River flow survey"})
	r.retroOnAWaitingParent(held, run)
	r.applyAsTheDaemon("controller", "tick-"+run.parent.Key, intake.ControllerTick{})
	r.seedRanAfterStatusWrite(held, run)
	t.Logf("the person's retro of %s, awaiting its children, ended the wait of %s before the status repair's tick wrote over it", run.parent.Key, run.root.Key)
}

// A person's retro on a parent already awaiting its children, applied by the running daemon, ends
// the wait of its child's step before a restart's status repair (workflow's booted, through
// correctStatuses) writes the parent's phase status over the retro, while R's seeds are still held
// in the outbox. With the end at the event and the repair's wait on a queued seed taken out R stays
// waiting: on boot the repair's row and R's seed are in the outbox together in no fixed order.
//
//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroOnAWaitingParentEndsTheWaitBeforeTheBootsStatusRepair(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Sluice gate timer", "Canal lock renewal"})
	r.retroOnAWaitingParent(held, run)
	booted := r.bootFacts()
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	testwait.Eventually(t, "the daemon to apply its boot fact", func() bool { return r.bootFacts() == booted+1 })
	r.seedRanAfterStatusWrite(held, run)
	t.Logf("the person's retro of %s, awaiting its children, ended the wait of %s before the boot's status repair wrote over it", run.parent.Key, run.root.Key)
}
