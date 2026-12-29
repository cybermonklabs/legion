package supervise

import (
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type durableReports struct {
	mu    sync.Mutex
	heard []ClaimState
}

func (r *durableReports) listen(h *harness) {
	h.m.OnDurableState(func(_ Claim, state ClaimState) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.heard = append(r.heard, state)
	})
}

func (r *durableReports) take() []ClaimState {
	r.mu.Lock()
	defer r.mu.Unlock()
	heard := slices.Clone(r.heard)
	r.heard = nil
	return heard
}

var turnEndAndResultOrders = []struct {
	name   string
	finish func(h *harness, delivery string)
}{
	{name: "the turn ends, then its result", finish: func(h *harness, delivery string) {
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		if c := h.claim().Pending; c == nil || c.ID != delivery {
			h.t.Fatalf("the turn's end left %+v pending, want %s held until its prompt's result", c, delivery)
		}
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: delivery, AgentInvoked: true})
	}},
	{name: "the result comes first", finish: func(h *harness, delivery string) {
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: delivery, AgentInvoked: true})
		if c := h.claim().Pending; c == nil || c.ID != delivery {
			h.t.Fatalf("the result inside the turn left %+v pending, want %s held until its turn's end", c, delivery)
		}
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
	}},
}

func TestTheRetirementOfTheRelaunchSentenceReportsTheIdleClaim(t *testing.T) {
	t.Parallel()
	for _, order := range turnEndAndResultOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})
			h.reportActivity("subagent")
			h.observe(runtime.Gone)
			h.relaunched()
			sentence := h.pending()
			if !sentence.Relaunch() || sentence.TaskLaunch != nil {
				t.Fatalf("the relaunched claim holds %+v, want the daemon's own delivery of the relaunch's sentence, which carries no task launch", sentence)
			}
			reports := &durableReports{}
			reports.listen(h)
			h.must(StreamTurnStart{Claim: testToken})
			if c := h.claim().Pending; c == nil || c.ID != sentence.ID || c.ConfirmedAt.IsZero() {
				t.Fatalf("the turn's start left %+v pending, want the sentence %s confirmed: the turn is the sentence's", c, sentence.ID)
			}
			reports.take()

			order.finish(h, sentence.ID)

			if c := h.claim(); c.State != StateIdle || c.Pending != nil {
				t.Fatalf("after the sentence's turn and result the claim stands %s holding %+v, want it idle with the sentence retired", c.State, c.Pending)
			}
			if heard := reports.take(); !slices.Equal(heard, []ClaimState{StateIdle}) {
				t.Fatalf("the retirement of the sentence reported the durable states %v, want idle once: with nothing pending after the sentence, "+
					"that report is the only thing that tells the daemon the claim stands idle, and without it a claim that holds a task launch "+
					"is never offered its task again", heard)
			}
		})
	}
}

func TestTheRetirementOfADeliveryOfNoTaskLaunchThatIsNotTheRelaunchSentenceReportsNothing(t *testing.T) {
	t.Parallel()
	for _, order := range turnEndAndResultOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			reports := &durableReports{}
			reports.listen(h)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
			delivery := h.pending()
			if delivery.Relaunch() || delivery.TaskLaunch != nil {
				t.Fatalf("the claim holds %+v, want a delivery that is neither the relaunch's sentence nor a task launch", delivery)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if heard := reports.take(); !slices.Contains(heard, StateWorking) {
				t.Fatalf("the delivery's turn start reported the durable states %v, want working among them: the listener hears no report", heard)
			}

			order.finish(h, delivery.ID)

			if c := h.claim(); c.State != StateIdle || c.Pending != nil {
				t.Fatalf("after the delivery's turn and result the claim stands %s holding %+v, want it idle with the delivery retired", c.State, c.Pending)
			}
			if heard := reports.take(); len(heard) != 0 {
				t.Fatalf("the retirement of a plain delivery reported the durable states %v, want none", heard)
			}
		})
	}
}
