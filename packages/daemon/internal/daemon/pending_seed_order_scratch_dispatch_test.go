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

func (r *personHandoverRig) noParentStatusWrite(key string, previous int) {
	r.t.Helper()
	r.dispatchRowsDone(key)
	if got := r.parentStatusWrites(key); got != previous {
		r.t.Fatalf("the daemon wrote %d status rows for %s after admission, want none", got-previous, key)
	}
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
	testwait.Eventually(t, "the restarted daemon to commit its boot fact", func() bool { return r.bootFacts() == boots+1 })
	held.release(run.root.Key)
	r.checkRetroQuestion(run)
	r.waitPendingBasisSeeds(run.root.Key, "the boot after the person's status write")
	r.noParentStatusWrite(run.parent.Key, writes)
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
