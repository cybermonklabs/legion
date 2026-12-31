package daemon

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func aliveObservation(m *supervise.Machine) supervise.RuntimeObservation {
	return supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *m.Claim().Locator, Kind: runtime.Alive, At: time.Now()}}
}

func TestABusyRecordedTurnHoldsNoOtherClaimsTaskAndEndsAtItsStreamsEnd(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	var implementing atomic.Bool
	implementing.Store(true)
	rig.sup.deps.StepStands = func(_ context.Context, _ supervise.Claim, d supervise.Delivery) (bool, error) {
		return d.Phase != phase.Implementing || implementing.Load(), nil
	}
	implementerConn := fake.NewConn()
	implementer, writing := rig.ready(claim.RoleImplementer, implementerConn)
	testerConn := fake.NewConn()
	tester, waiting := rig.ready(claim.RoleTester, testerConn)

	implementerConn.FailPrompt(keptBusy)
	implementerConn.SetStreaming(true)
	if err := writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "implement the plan", ID: "outbox:1",
		Phase: phase.Implementing, Generation: 1}); err != nil {
		t.Fatalf("deliver the implementer's task: %v", err)
	}
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", writing.Wait)
	if view := writing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the implementer is %s after its agent answered busy, want it working", view.State)
	}
	implementing.Store(false)

	if err := waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: tester, Task: "test the branch", ID: "outbox:2",
		Phase: phase.Testing, Generation: 1}); err != nil {
		t.Fatalf("deliver the tester's task: %v", err)
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", waiting.Wait)
	if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test the branch" {
		t.Fatalf("the tester was prompted %+v while the implementer's busy turn ran, want its own task at once, once", prompts)
	}

	implementerConn.SetStreaming(false)
	if err := writing.Handle(rig.ctx, aliveObservation(writing)); err != nil {
		t.Fatalf("the sweep over the implementer: %v", err)
	}
	if view := writing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the implementer is %s after a sweep, want it working until its stream ends the turn", view.State)
	}

	rig.sup.post(implementer, supervise.StreamTurnEnd{Claim: implementer})
	testwait.Eventually(t, "the implementer to be idle once its turn ended", func() bool {
		return writing.View().State == supervise.StateIdle
	})
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", writing.Wait)
	if sent := implementerConn.Prompts(); len(sent) != 1 {
		t.Fatalf("the implementer was sent %+v, want the one send its agent answered busy and no resend for the finished phase", sent)
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", waiting.Wait)
	if prompts := testerConn.Prompts(); len(prompts) != 1 {
		t.Fatalf("the tester was prompted %+v once the implementer's turn ended, want its one task alone", prompts)
	}
}
