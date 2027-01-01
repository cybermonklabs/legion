package supervise

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// A task's report can reach Dispatch before the end of the turn that wrote it reaches the daemon. The
// daemon settles a reported task's delivery once its claim is idle (daemon/task_launch_delivery.go), but
// the prompt's result, which marks the delivery ran (promptResulted, markDeliveryRan), may still be
// owed then: a drop in that gap leaves the result no row, and its mark is lost without a word.
func TestASettledTaskDeliveryIsKeptUntilItsPromptResultMarksItRan(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	const delivery = "binding-1"
	launch := claim.TaskLaunch{Issue: "LEGION-1", Task: "build", Attempt: "attempt-1", Launch: 1}
	h.must(RequestDeliver{Claim: h.token, ID: delivery, Task: "build it", TaskLaunch: &launch})
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: delivery})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if c := h.claim(); c.State != StateIdle || c.Pending == nil || c.Pending.ID != delivery || c.Pending.ConfirmedAt.IsZero() || c.Pending.Ran {
		t.Fatalf("after the turn's end the claim is %s holding %+v, want idle with the confirmed delivery %s and no result yet", c.State, c.Pending, delivery)
	}
	if err := h.m.DropSettledTaskDelivery(h.ctx, launch); err != nil {
		t.Fatal(err)
	}
	if p := h.claim().Pending; p == nil || p.ID != delivery {
		t.Fatalf("the settled delivery was dropped while its prompt's result was owed: pending %+v", p)
	}
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: delivery, AgentInvoked: true})
	if p := h.claim().Pending; p == nil || p.ID != delivery || !p.Ran {
		t.Fatalf("after the prompt's result the claim holds %+v, want delivery %s marked ran", p, delivery)
	}
	if err := h.m.DropSettledTaskDelivery(h.ctx, launch); err != nil {
		t.Fatal(err)
	}
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the settled delivery that ran is still held: %+v", p)
	}
}

func TestATaskDeliveryReportedDuringItsTurnSettlesOnceItsTurnAndResultAreIn(t *testing.T) {
	t.Parallel()
	for _, resultFirst := range []bool{false, true} {
		h := newHarness(t)
		h.reach(StateReady)
		const delivery = "binding-1"
		launch := claim.TaskLaunch{Issue: "LEGION-1", Task: "build", Attempt: "attempt-1", Launch: 1}
		idle := 0
		h.m.OnDurableState(func(_ Claim, state ClaimState) {
			if state == StateIdle {
				idle++
			}
		})
		h.must(RequestDeliver{Claim: h.token, ID: delivery, Task: "build it", TaskLaunch: &launch})
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: delivery})
		if err := h.m.DropSettledTaskDelivery(h.ctx, launch); err != nil {
			t.Fatal(err)
		}
		if p := h.claim().Pending; p == nil || p.ID != delivery {
			t.Fatalf("result first=%t: the delivery was dropped while its turn ran: pending %+v", resultFirst, p)
		}
		if resultFirst {
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: delivery, AgentInvoked: true})
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
		} else {
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: delivery, AgentInvoked: true})
		}
		if c := h.claim(); c.State != StateIdle || c.Pending == nil || !c.Pending.Ran || idle != 1 {
			t.Fatalf("result first=%t: after the turn and its result the claim is %s holding %+v and reported idle %d times; want idle holding the ran delivery, reported idle once so the daemon settles it",
				resultFirst, c.State, c.Pending, idle)
		}
		if err := h.m.DropSettledTaskDelivery(h.ctx, launch); err != nil {
			t.Fatal(err)
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("result first=%t: the settled delivery that ran is still held: %+v", resultFirst, p)
		}
	}
}
