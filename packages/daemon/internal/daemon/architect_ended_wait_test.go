package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// endedWaitRig is an architect that holds a task it has not taken, and a board on which a wait that it declared ended.
type endedWaitRig struct {
	*waitingStepRig
	w     *workflowRuntime
	board dispatch.WorkflowSnapshot
}

func newEndedWaitRig(t *testing.T, deadline bool) *endedWaitRig {
	t.Helper()
	r := &endedWaitRig{waitingStepRig: &waitingStepRig{newsRuleRig: newNewsRuleRig(t, false)}, board: answeredWait(pathRoot)}
	if deadline {
		wait := &r.board.People.Waits[0]
		past := time.Now().Add(-time.Minute)
		wait.Answered, wait.Deadline = nil, &past
		r.board.People.Asks[0].State, r.board.People.Asks[0].WaitingOn = "open", "human"
	}
	client := answeredWaitBoard{Client: r.client, snapshot: r.board}
	r.runner.dispatch = client
	r.w = &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	r.sup.deps.WaitTaskCurrent = func(ctx context.Context, c supervise.Claim, id string) (bool, error) {
		return r.w.waitTaskCurrent(ctx, c, id)
	}
	r.boots()
	r.hello(r.machine)
	r.step(heldStepAsk)
	r.runs(record.OutboxKindSupervise)
	if held := r.machine.Claim(); held.Pending == nil || !held.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("UNKNOWN: the architect holds %+v, want a task that it has not taken", held.Pending)
	}
	return r
}

// rereads is what the daemon does each time it reads the issue's workflow.
func (r *endedWaitRig) rereads() {
	r.t.Helper()
	if err := r.w.reconcilePersonWaits(r.ctx, r.board); err != nil {
		r.t.Fatalf("read the waits of the issue: %v", err)
	}
	r.runs(record.OutboxKindSupervise)
	held := r.machine.Claim()
	r.t.Logf("OBSERVED: after a read of the issue %d starts wait; the architect is %s, and a stop holds: %t",
		len(r.held(startOf(pathRoot, claim.RoleArchitect, false))), held.State, held.StopHolds())
}

func (r *endedWaitRig) heard() (times int) {
	for _, task := range r.typed {
		times += strings.Count(task, "Your wait wait-1 on")
	}
	return times
}

func TestEndedWaitOfAnArchitectThatAPersonStopped(t *testing.T) {
	t.Parallel()
	for _, deadline := range []bool{false, true} {
		end := map[bool]string{false: "the answer", true: "the deadline"}[deadline]
		for name, event := range map[string]func(r *endedWaitRig){
			"no stop": func(r *endedWaitRig) { r.rereads() },
			"its word waits, and a person stops the architect and retries": func(r *endedWaitRig) {
				r.rereads()
				r.aPersonStops()
				r.runs(record.OutboxKindSupervise)
				r.asks(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
			},
			"it comes while the architect is stopped": func(r *endedWaitRig) {
				r.aPersonStops()
				r.runs(record.OutboxKindSupervise)
				r.rereads()
				if held := r.machine.Claim(); !held.StopHolds() || held.State != supervise.StateQueued {
					r.t.Errorf("the word of an ended wait left the architect %s, and the person's stop holds: %t; want it stopped", held.State, held.StopHolds())
					return
				}
				r.asks(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
			},
		} {
			t.Run(end+"; "+name, func(t *testing.T) {
				t.Parallel()
				r := newEndedWaitRig(t, deadline)
				event(r)
				r.works()
				for range 2 {
					r.rereads()
					r.works()
				}
				if got := r.heard(); got != 1 {
					t.Errorf("the architect heard of its ended wait %d times, want once", got)
				}
			})
		}
	}
}
