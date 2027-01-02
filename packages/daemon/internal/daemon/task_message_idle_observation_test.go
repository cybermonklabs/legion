package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestATaskMadeCurrentDuringTheTurnOfAMessageBindsOnceThatTurnEnded: an agent whose claim the task path
// holds works on a delivery that names no task launch, a news-only start or a person's message, when its
// task becomes current. The task's pass meets the delivery and waits for its end. The turn ends and the
// prompt's result comes, in either order, and nothing else happens on the issue. The claim reports idle
// once, and the task is bound to the agent. An agent run already reported its end before this change, so
// its row is the control that the rig can bind at all.
func TestATaskMadeCurrentDuringTheTurnOfAMessageBindsOnceThatTurnEnded(t *testing.T) {
	t.Parallel()
	news := func(worker claim.Token) supervise.RequestDeliver {
		return supervise.RequestDeliver{Claim: worker, ID: "outbox:29", Phase: phase.Implementing, Generation: 1,
			Task: "The approved design of LEGION-209 changed.", News: []byte(`{"spec":{"from":1,"to":2}}`), NewsOnly: true}
	}
	message := func(worker claim.Token) supervise.RequestDeliver {
		return supervise.RequestDeliver{Claim: worker, ID: "message-1", Task: "Please also read the design's new section."}
	}
	for _, row := range []struct {
		name               string
		deliver            func(claim.Token) supervise.RequestDeliver
		agentRun, endFirst bool
	}{
		{"a news-only start: the turn ends, then its result", news, false, true},
		{"a news-only start: the result comes first", news, false, false},
		{"a person's message: the turn ends, then its result", message, false, true},
		{"a person's message: the result comes first", message, false, false},
		{"an agent run's news-only start: the turn ends, then its result", news, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newIdleTaskRig(t, false)
			if !row.agentRun {
				r.registry.Forget(r.worker)
			}
			handle := func(ev supervise.Event) {
				t.Helper()
				if err := r.machine.Handle(t.Context(), ev); err != nil {
					t.Fatalf("%T: %v", ev, err)
				}
			}
			request := row.deliver(r.worker)
			handle(request)
			r.passWhileWorking(request.ID)
			if c := r.machine.Claim(); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ID != request.ID || c.Pending.TaskLaunch != nil {
				t.Fatalf("the agent is %s holding %+v, want it at work on %s, which names no task launch", c.State, c.Pending, request.ID)
			}

			ends := []supervise.Event{
				supervise.StreamPromptResult{Claim: r.worker, DeliveryID: request.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted},
				supervise.StreamTurnEnd{Claim: r.worker},
			}
			if row.endFirst {
				ends[0], ends[1] = ends[1], ends[0]
			}
			for _, end := range ends {
				handle(end)
			}
			if n := r.idles.Load(); n != 1 {
				t.Fatalf("the end of %s reported the claim idle %d times, want once: the task's pass waits for that end, and only this report wakes it",
					request.ID, n)
			}
			testwait.Eventually(t, "the task to be bound to the idle agent", func() bool {
				select {
				case err := <-r.passes:
					if err != nil {
						t.Fatalf("the task pass of the idle agent: %v", err)
					}
				default:
				}
				bound, err := r.st.ReadTaskLaunch(t.Context(), r.launch.TaskLaunch, r.launch.TeamRun)
				if err != nil {
					t.Fatal(err)
				}
				return bound.Session == r.machine.Claim().Session && bound.ProcessGeneration == r.machine.Claim().Generation
			})
		})
	}
}
