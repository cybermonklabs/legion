package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func retroWorld(t *testing.T, held *outboxHold, holdSeed bool) (*personHandoverRig, pendingRun) {
	t.Helper()
	r := newPersonHandoverRig(t, 4)
	r.tune = func(o *overrides) { o.holdOutbox = held.holds }
	r.boot()
	recordOutboxWrites(t, r.pool)
	run := r.pendingWorld([]string{"Water level measurement", "River project"}, pendingOptions{place: ancestorLive})
	r.dispatchRowsDone(run.parent.Key)
	if holdSeed {
		held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	}
	r.registerOn(run.basisRun)
	r.pendingRegistered(run.basisRun, run.ask, phase.Admitted)
	if holdSeed {
		if r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed) == 0 {
			t.Fatalf("the registration of %s queued no pending seed to hold", run.root.Key)
		}
	} else {
		r.waitPendingBasisSeeds(run.root.Key, "registration")
		r.pendingRegistered(run.basisRun, run.ask, phase.Admitted)
	}
	return r, run
}

<<<<<<< HEAD
func (r *personHandoverRig) checkRetroQuestion(run pendingRun) {
	r.t.Helper()
	parent := r.basisWorkflow(run.parent.Key)
	if !parent.Open || parent.Status != "retro" {
		r.t.Fatalf("Dispatch's workflow of %s has status %s, open %t, want the person's retro", run.parent.Key, parent.Status, parent.Open)
	}
	r.basisOpenChild(run.parent.Key, run.root.Key)
	if !slices.ContainsFunc(parent.Asks, func(ask dispatch.WorkflowAsk) bool {
		return ask.ID == run.ask && ask.Revision > 0 && ask.State == "open"
	}) {
		r.t.Fatalf("the person's status change did not leave its exact approval request %s open on %s", run.ask, run.parent.Key)
||||||| merged common ancestors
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
=======
func (r *personHandoverRig) seedRunsAfterTheRetro(held *outboxHold, run pendingRun) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the outbox to finish the status rows of "+run.parent.Key, func() bool {
		return r.outboxCount(run.parent.Key, record.OutboxKindDispatchStatus) == 0
	})
	shown := r.issue(run.parent.Key).Status
	t.Logf("with the pending-basis seed of %s held, the status rows of %s are done; Dispatch shows %s %s", run.root.Key, run.parent.Key, run.parent.Key, shown)
	if shown != "retro" {
		t.Fatalf("Dispatch shows %s %s once its status rows are done, want the person's retro: the daemon writes no status over it", run.parent.Key, shown)
>>>>>>> d4c493a1
	}
	r.pendingEnded(run.basisRun, run.ask, "", phase.Admitted)
}

func (r *personHandoverRig) parentStatusWrites(key string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox_written where issue = $1 and kind = 'dispatch_status'`, key).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

<<<<<<< HEAD
func (r *personHandoverRig) noParentStatusWrite(key string, previous int) {
	r.t.Helper()
	r.dispatchRowsDone(key)
	if got := r.parentStatusWrites(key); got != previous {
		r.t.Fatalf("the daemon wrote %d status rows for %s after admission, want none", got-previous, key)
	}
||||||| merged common ancestors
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

//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroEndsTheWaitWhenTheSeedRunsBeforePsStatusWrite(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Beehive scale logger", "Rooftop pollinator gardens"})
	held.hold(run.parent.Key, record.OutboxKindDispatchStatus)
	r.setStatus(run.parent.Key, "retro")
	r.pendingEnded(run.basisRun, run.ask, "", phase.Admitted)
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
=======
//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroEndsTheWaitWhenTheSeedRunsAfterIt(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Compost bay thermometer", "Allotment soil stewardship"})
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	r.setStatus(run.parent.Key, "retro")
	r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "retro" }))
	testwait.Eventually(t, "the pass "+run.parent.Key+"'s retro owes to move it to awaiting_children", func() bool {
		return r.record(run.parent.Key).Phase == phase.AwaitingChildren
	})
	r.seedRunsAfterTheRetro(held, run)
	t.Logf("the person's retro of %s ended the wait of %s with the seed run after it", run.parent.Key, run.root.Key)
>>>>>>> d4c493a1
}

func (r *personHandoverRig) bootFacts() int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`).Scan(&count); err != nil {
		r.t.Fatalf("count the boot facts: %v", err)
	}
	return count
}

func (r *personHandoverRig) observedPersonRetro(run pendingRun) {
	r.t.Helper()
	r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool {
		return e.status() == "retro" && e.Actor.Kind == "user"
	}))
}

//nolint:paralleltest // Each scratch Dispatch uses its own service and holds its boot and request bounds.
func TestAPersonsRetroEndsTheWaitWhenTheSeedRunsAfterPsStatusWrite(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, true)
	writes := r.parentStatusWrites(run.parent.Key)
	r.setStatus(run.parent.Key, "retro")
	r.observedPersonRetro(run)
	held.release(run.root.Key)
	r.waitPendingBasisSeeds(run.root.Key, "the person's status write")
	r.checkRetroQuestion(run)
	r.noParentStatusWrite(run.parent.Key, writes)
}

//nolint:paralleltest // Each scratch Dispatch uses its own service and holds its boot and request bounds.
func TestAPersonsRetroEndsTheWaitWhenTheSeedRunsBeforePsStatusWrite(t *testing.T) {
	r, run := retroWorld(t, &outboxHold{}, false)
	writes := r.parentStatusWrites(run.parent.Key)
	r.setStatus(run.parent.Key, "retro")
	r.observedPersonRetro(run)
	r.checkRetroQuestion(run)
	r.noParentStatusWrite(run.parent.Key, writes)
}

//nolint:paralleltest // Each scratch Dispatch uses its own service and holds its boot and request bounds.
func TestAPersonsRetroWhileTheDaemonIsDownEndsTheWaitAfterTheBoot(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, false)
	writes, boots := r.parentStatusWrites(run.parent.Key), r.bootFacts()
	r.d.stop()
	r.setStatus(run.parent.Key, "retro")
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	rebindHeldPorts(t, &r.cfg)
	r.boot()
<<<<<<< HEAD
	testwait.Eventually(t, "the restarted daemon to commit its boot fact", func() bool { return r.bootFacts() == boots+1 })
	held.release(run.root.Key)
	r.checkRetroQuestion(run)
	r.waitPendingBasisSeeds(run.root.Key, "the boot after the person's status write")
	r.noParentStatusWrite(run.parent.Key, writes)
||||||| merged common ancestors
	testwait.Eventually(t, "the daemon to apply its boot fact", func() bool { return r.bootFacts() == booted+1 })
	testwait.Eventually(t, "the boot to queue the pending-basis seed of "+run.root.Key, func() bool {
		return r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed) > 0
	})
	testwait.Eventually(t, "the release of "+run.parent.Key+"'s hold to move it to awaiting_children", func() bool {
		return r.record(run.parent.Key).Phase == phase.AwaitingChildren
	})
	r.seedRanAfterStatusWrite(held, run)
	t.Logf("the person's retro of %s, given while no daemon ran, ended the wait of %s after the boot", run.parent.Key, run.root.Key)
=======
	testwait.Eventually(t, "the daemon to apply its boot fact", func() bool { return r.bootFacts() == booted+1 })
	testwait.Eventually(t, "the boot to queue the pending-basis seed of "+run.root.Key, func() bool {
		return r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed) > 0
	})
	testwait.Eventually(t, "the release of "+run.parent.Key+"'s hold to move it to awaiting_children", func() bool {
		return r.record(run.parent.Key).Phase == phase.AwaitingChildren
	})
	r.seedRunsAfterTheRetro(held, run)
	t.Logf("the person's retro of %s, given while no daemon ran, ended the wait of %s after the boot", run.parent.Key, run.root.Key)
>>>>>>> d4c493a1
}

//nolint:paralleltest // Each scratch Dispatch uses its own service and holds its boot and request bounds.
func TestAPersonsRetroOnAWaitingParentEndsTheWaitBeforeTheStatusRepairsTick(t *testing.T) {
	r, run := retroWorld(t, &outboxHold{}, false)
	writes := r.parentStatusWrites(run.parent.Key)
	r.setStatus(run.parent.Key, "retro")
	r.observedPersonRetro(run)
	r.checkRetroQuestion(run)
	r.applyAsTheDaemon("controller", "tick-"+run.parent.Key, intake.ControllerTick{})
	r.noParentStatusWrite(run.parent.Key, writes)
	r.checkRetroQuestion(run)
}

//nolint:paralleltest // Each scratch Dispatch uses its own service and holds its boot and request bounds.
func TestAPersonsRetroOnAWaitingParentEndsTheWaitBeforeTheBootsStatusRepair(t *testing.T) {
	r, run := retroWorld(t, &outboxHold{}, false)
	writes, boots := r.parentStatusWrites(run.parent.Key), r.bootFacts()
	r.setStatus(run.parent.Key, "retro")
	r.observedPersonRetro(run)
	r.checkRetroQuestion(run)
	r.restart()
	testwait.Eventually(t, "the restarted daemon to commit its boot fact", func() bool { return r.bootFacts() == boots+1 })
	r.noParentStatusWrite(run.parent.Key, writes)
	r.checkRetroQuestion(run)
}

//nolint:paralleltest // Each scratch Dispatch uses its own service and holds its boot and request bounds.
func TestAPersonsRetroAfterAHeldSessionSetBackEndsTheWait(t *testing.T) {
	for _, tc := range []struct {
		name    string
		restart bool
	}{{name: "running"}, {name: "restart", restart: true}} {
		t.Run(tc.name, func(t *testing.T) {
			held := &outboxHold{}
			r, run := retroWorld(t, held, true)
			writes := r.parentStatusWrites(run.parent.Key)
			r.patch(run.parent.Key, asSession, map[string]any{"status": "retro"})
			r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool {
				return e.status() == "retro" && e.Actor.Kind == "session"
			}))
			r.pendingRegistered(run.basisRun, run.ask, phase.Admitted)
			r.noParentStatusWrite(run.parent.Key, writes)
			if tc.restart {
				r.d.stop()
			}
			r.setStatus(run.parent.Key, "in_progress")
			if !tc.restart {
				r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool {
					return e.status() == "in_progress" && e.Actor.Kind == "user"
				}))
				r.pendingRegistered(run.basisRun, run.ask, phase.Admitted)
			}
			r.setStatus(run.parent.Key, "retro")
			if tc.restart {
				rebindHeldPorts(t, &r.cfg)
				r.boot()
			}
			r.observedPersonRetro(run)
			held.release(run.root.Key)
			r.waitPendingBasisSeeds(run.root.Key, "the person's newer status event")
			r.checkRetroQuestion(run)
			r.noParentStatusWrite(run.parent.Key, writes)
		})
	}
}
<<<<<<< HEAD
||||||| merged common ancestors

func (r *personHandoverRig) retroOnAWaitingParent(held *outboxHold, run pendingRun) {
	r.t.Helper()
	r.awaitChildrenByHand(run.parent.Key, run.root.Key)
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	r.setStatus(run.parent.Key, "retro")
	r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "retro" }))
}

//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroOnAWaitingParentEndsTheWaitBeforeTheStatusRepairsTick(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Weir gauge logger", "River flow survey"})
	r.retroOnAWaitingParent(held, run)
	r.applyAsTheDaemon("controller", "tick-"+run.parent.Key, intake.ControllerTick{})
	r.seedRanAfterStatusWrite(held, run)
	t.Logf("the person's retro of %s, awaiting its children, ended the wait of %s before the status repair's tick wrote over it", run.parent.Key, run.root.Key)
}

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
=======

func (r *personHandoverRig) retroOnAWaitingParent(held *outboxHold, run pendingRun) {
	r.t.Helper()
	r.awaitChildrenByHand(run.parent.Key, run.root.Key)
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	r.setStatus(run.parent.Key, "retro")
	r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "retro" }))
}

//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroOnAWaitingParentEndsTheWait(t *testing.T) {
	held := &outboxHold{}
	r, run := retroWorld(t, held, []string{"Weir gauge logger", "River flow survey"})
	r.retroOnAWaitingParent(held, run)
	r.seedRunsAfterTheRetro(held, run)
	t.Logf("the person's retro of %s, awaiting its children, ended the wait of %s", run.parent.Key, run.root.Key)
}
>>>>>>> d4c493a1
