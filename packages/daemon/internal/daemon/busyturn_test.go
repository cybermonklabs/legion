package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// aliveObservation is the runtime's sweep finding the claim's process running, as the daemon
// posts it.
func aliveObservation(m *supervise.Machine) supervise.RuntimeObservation {
	return supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *m.Claim().Locator, Kind: runtime.Alive, At: time.Now()}}
}

// A claim in the turn its agent's take of a task opened holds its pod as any claim in a turn does:
// the idle rule releases only a pod whose live claims are ready or idle (workflow.IdleRelease's
// IdleHoldInTurn), and it reads the state the machine wrote to the store. The pod the rig leaves is
// one the rule releases, which is the control; the same pod, once its implementer takes the task
// the sweep published it, is held in_turn, and the daemon's own pass queues none of a release's
// rows.
func TestAClaimInTheTurnItsTakeOpenedIsNotReleasedAsIdle(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	decide := func() workflow.IdleDecision {
		t.Helper()
		var decision workflow.IdleDecision
		if _, err := rig.st.ReleaseIdleIssue(ctx, "legion", rig.issue.Key, func(view pods.IdleView) (store.IdleReleaseMark, error) {
			decision = workflow.IdleRelease(view, time.Now().UTC(), rig.w.idlePeriod, runtime.PodImageConfigured, false)
			return store.IdleReleaseMark{}, nil
		}, nil); err != nil {
			t.Fatalf("read the pod's idle decision: %v", err)
		}
		return decision
	}
	if decision := decide(); !decision.Release {
		t.Fatalf("the rule holds the rig's quiet pod for %s, want it released: the hold below means nothing otherwise", decision.Hold)
	}

	// The daemon's sweep finds the idle implementer's process alive and publishes it its phase's
	// task, and its agent takes it. Neither that take nor the pass after it queues a row: the
	// implementer holds its role idle and working alike, so the take changes no role holder, and
	// the pass holds the pod.
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, fake.NewConn())
	queued := rig.queuedBy(t, func() {
		if err := rig.machine.Handle(ctx, aliveObservation(rig.machine)); err != nil {
			t.Fatalf("the sweep over the idle implementer: %v", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
		sent := tasksOf(rig.sup).to(rig.token)
		if len(sent) != 1 || sent[0].EventID == "" {
			t.Fatalf("publishes = %+v, want the one the sweep made, stored", sent)
		}
		if err := rig.machine.Handle(ctx, supervise.StreamCardTaken{Claim: rig.token, EventID: sent[0].EventID}); err != nil {
			t.Fatalf("the implementer's take of its task: %v", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
		if got := rig.machine.Claim().State; got != supervise.StateWorking {
			t.Fatalf("the implementer is %s after its take, want it working", got)
		}

		if decision := decide(); decision.Release || decision.Hold != workflow.IdleHoldInTurn {
			t.Fatalf("the rule's decision over the pod of the working implementer = %+v, want it held %s", decision, workflow.IdleHoldInTurn)
		}
		rig.w.releaseIdlePod(ctx, rig.issue.Key)
	})
	if len(queued) != 0 {
		t.Fatalf("queued rows = %v, want none: the pod is held for the implementer's turn", queued)
	}
	if rig.marked(t) {
		t.Fatal("the pod was marked for release while its implementer was in a turn")
	}
	if got := rig.machine.Claim(); got.State != supervise.StateWorking || got.Released() {
		t.Fatalf("the implementer after the release pass = %s by %s, want it still working", got.State, got.SuspendedBy)
	}
}
