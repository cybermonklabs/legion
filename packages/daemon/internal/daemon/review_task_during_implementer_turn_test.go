package daemon

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The reviewer of an issue starts its task at once while the issue's implementer is in a turn: its
// delivery does not wait for the implementer.
func TestAReviewTaskGoesAtOnceWhileTheImplementerIsInATurn(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	implementer, writing := rig.ready(claim.RoleImplementer, fake.NewConn())
	reviewerConn := fake.NewConn()
	reviewer, reviewing := rig.ready(claim.RoleReviewer, reviewerConn)

	for _, ev := range []supervise.Event{
		supervise.RequestDeliver{Claim: implementer, Task: "implement the plan", ID: "outbox:1", Phase: phase.Implementing, Generation: 1},
		supervise.StreamTurnStart{Claim: implementer},
	} {
		if err := writing.Handle(rig.ctx, ev); err != nil {
			t.Fatalf("handle %T for the implementer: %v", ev, err)
		}
	}
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", writing.Wait)
	if view := writing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the implementer is %s once its turn started, want working", view.State)
	}

	if err := reviewing.Handle(rig.ctx, supervise.RequestDeliver{Claim: reviewer, Task: "review the branch", ID: "outbox:2",
		Phase: phase.Reviewing, Generation: 1}); err != nil {
		t.Fatalf("deliver the reviewer's task: %v", err)
	}
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewing.Wait)
	if prompts := reviewerConn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != "outbox:2" {
		t.Fatalf("the reviewer was prompted %+v while the implementer's turn was open, want its own task at once, once", prompts)
	}
}

// The reviewer of an issue starts its task at once while the issue's implementer runs a turn that its
// busy agent runs on its own (its background job): its delivery does not wait for that turn either.
func TestAReviewTaskGoesAtOnceWhileTheImplementersBusyTurnRuns(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	var implementing atomic.Bool
	implementing.Store(true)
	rig.sup.deps.StepStands = func(_ context.Context, _ supervise.Claim, d supervise.Delivery) (bool, error) {
		return d.Phase != phase.Implementing || implementing.Load(), nil
	}
	implementerConn := fake.NewConn()
	implementer, writing := rig.ready(claim.RoleImplementer, implementerConn)
	reviewerConn := fake.NewConn()
	reviewer, reviewing := rig.ready(claim.RoleReviewer, reviewerConn)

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

	if err := reviewing.Handle(rig.ctx, supervise.RequestDeliver{Claim: reviewer, Task: "review the branch", ID: "outbox:2",
		Phase: phase.Reviewing, Generation: 1}); err != nil {
		t.Fatalf("deliver the reviewer's task: %v", err)
	}
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewing.Wait)
	if prompts := reviewerConn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != "outbox:2" {
		t.Fatalf("the reviewer was prompted %+v while the implementer's busy turn ran, want its own task at once, once", prompts)
	}
}
