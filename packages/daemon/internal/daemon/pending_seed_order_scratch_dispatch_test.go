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

func (r *personHandoverRig) refuseSignOff(run pendingRun) {
	t := r.t
	t.Helper()
	r.moveRecord(run.parent.Key, phase.Accepting)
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
	if refused.Refusal == nil || refused.Refusal.Code != "SIGNOFF_RESTING_ROOT_IN_WORKFLOW" || !strings.Contains(refused.Refusal.Message, run.root.Key) {
		t.Fatalf("the sign-off of %s while %s waits on its request = %+v, want SIGNOFF_RESTING_ROOT_IN_WORKFLOW naming %s", run.parent.Key, run.root.Key, refused.Refusal, run.root.Key)
	}
	if standing := r.record(run.parent.Key).Phase; standing != phase.Accepting {
		t.Fatalf("%s stands at %s after its refused sign-off, want accepting: the daemon does not record it in retro", run.parent.Key, standing)
	}
	r.pendingRegistered(run.basisRun, run.ask, true, phase.Admitted)
	t.Logf("the sign-off of %s was refused while %s waits on its request: %s", run.parent.Key, run.root.Key, refused.Refusal.Message)
}

func retroWorld(t *testing.T, held *outboxHold, names []string) (*personHandoverRig, pendingRun) {
	t.Helper()
	r := newPersonHandoverRig(t, 16)
	r.tune = func(o *overrides) { o.holdOutbox = held.holds }
	r.boot()
	recordOutboxWrites(t, r.pool)
	run := r.pendingWorld(names, pendingOptions{place: ancestorLive})
	r.registerOn(run.basisRun)
	r.pendingRegistered(run.basisRun, run.ask, true, phase.Admitted)
	r.dispatchRowsDone(run.root.Key)
	r.refuseSignOff(run)
	r.dispatchRowsDone(run.root.Key)
	r.dispatchRowsDone(run.parent.Key)
	return r, run
}

func (r *personHandoverRig) seedRanAfterStatusWrite(held *outboxHold, run pendingRun) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the outbox to finish the status rows of "+run.parent.Key, func() bool {
		return r.outboxCount(run.parent.Key, record.OutboxKindDispatchStatus) == 0
	})
	shown := r.issue(run.parent.Key).Status
	t.Logf("with the pending-basis seed of %s held, the status rows of %s are done; Dispatch shows %s %s", run.root.Key, run.parent.Key, run.parent.Key, shown)
	if shown == "retro" {
		t.Fatalf("Dispatch still shows %s retro once its status rows are done: no status write landed over the person's retro, so this run proves no order", run.parent.Key)
	}
	r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == shown }))
	held.release(run.root.Key)
	testwait.Eventually(t, "the held pending-basis seed of "+run.root.Key+" to run", func() bool {
		return r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed) == 0
	})
	r.waitEndedAfterTheSeed(run, shown)
	r.pendingEnded(run.basisRun, run.ask, "", true, phase.Admitted)
}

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
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	r.setStatus(run.parent.Key, "retro")
	r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "retro" }))
	testwait.Eventually(t, "the pass "+run.parent.Key+"'s retro owes to move it to awaiting_children", func() bool {
		return r.record(run.parent.Key).Phase == phase.AwaitingChildren
	})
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
	held.hold(run.parent.Key, record.OutboxKindDispatchStatus)
	r.setStatus(run.parent.Key, "retro")
	r.pendingEnded(run.basisRun, run.ask, "", true, phase.Admitted)
	testwait.Eventually(t, "the pass "+run.parent.Key+"'s retro owes to move it to awaiting_children", func() bool {
		return r.record(run.parent.Key).Phase == phase.AwaitingChildren
	})
	if rows := r.outboxCount(run.parent.Key, record.OutboxKindDispatchStatus); rows == 0 {
		t.Fatalf("the outbox holds no status row of %s after the wait of %s ended: there was no status write to hold, so this run proves no order", run.parent.Key, run.root.Key)
	}
	held.release(run.parent.Key)
	r.dispatchRowsDone(run.parent.Key)
	t.Logf("the person's retro of %s ended the wait of %s with %s's status write held; Dispatch shows %s %s once it ran",
		run.parent.Key, run.root.Key, run.parent.Key, run.parent.Key, r.issue(run.parent.Key).Status)
}

func (r *personHandoverRig) bootFacts() int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`).Scan(&count); err != nil {
		r.t.Fatalf("count the boot facts: %v", err)
	}
	return count
}

// A person's retro given while no daemon runs ends the wait after the boot, with R's pending-basis
// seeds held through the boot until P's hold has cleared and P's status rows are done.
//
//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroWhileTheDaemonIsDownEndsTheWaitAfterTheBoot(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Lighthouse lamp rotator", "Coastal navigation heritage"})
	booted := r.bootFacts()
	r.d.stop()
	r.setStatus(run.parent.Key, "retro")
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	testwait.Eventually(t, "the daemon to apply its boot fact", func() bool { return r.bootFacts() == booted+1 })
	testwait.Eventually(t, "the boot to queue the pending-basis seed of "+run.root.Key, func() bool {
		return r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed) > 0
	})
	testwait.Eventually(t, "the release of "+run.parent.Key+"'s hold to move it to awaiting_children", func() bool {
		return r.record(run.parent.Key).Phase == phase.AwaitingChildren
	})
	r.seedRanAfterStatusWrite(held, run)
	t.Logf("the person's retro of %s, given while no daemon ran, ended the wait of %s after the boot", run.parent.Key, run.root.Key)
}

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
		stored, err := records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		var running []record.TaskID
		if stored != nil {
			for _, task := range stored.Tasks {
				if task.State == record.TaskRunning {
					running = append(running, task.ID)
				}
			}
		}
		if len(running) != 1 {
			return fmt.Errorf("read the task of %s whose start its wait holds: its plan at generation %d runs %d tasks, want one", key, issue.Generation, len(running))
		}
		now := time.Now().UTC()
		issue.Phase, issue.Hold, issue.Status = phase.AwaitingChildren, nil, "in_progress"
		issue.ChildrenWait = &record.ChildrenWait{Owner: running[0], Start: phase.Accepting, Task: "The accepting work of " + key + ", held.",
			Reason: key + " waits on its open child " + child + ".", Since: now, Children: []string{child}}
		issue.ChildrenWaitedAt = &now
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.AwaitingChildren})
	}); err != nil {
		t.Fatalf("record %s in awaiting_children: %v", key, err)
	}
}

func (r *personHandoverRig) retroOnAWaitingParent(held *outboxHold, run pendingRun) {
	r.t.Helper()
	r.awaitChildrenByHand(run.parent.Key, run.root.Key)
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	r.setStatus(run.parent.Key, "retro")
	r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "retro" }))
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
