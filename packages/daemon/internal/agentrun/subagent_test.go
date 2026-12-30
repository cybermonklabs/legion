package agentrun_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func (r *rig) costs() (costs []float64) {
	for _, end := range r.daemon.ends() {
		costs = append(costs, end.CostUSD)
	}
	return costs
}

func TestATurnForASubagentsEndBeginsWithItsFirstWork(t *testing.T) {
	t.Parallel()
	for name, work := range map[string]func(*agentruntest.Turn){
		"a tool call": func(turn *agentruntest.Turn) { turn.Announce("sleep 12") },
		"a text":      func(turn *agentruntest.Turn) { turn.Say("BGW7A3F") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					return agentruntest.Outcome{CostUSD: 1, Subagent: true}
				}
				r.launch()
				r.turn("m1", "Start two subagents.").next()
				pass(time.Second)
				for _, own := range []agentruntest.Outcome{{CostUSD: 2, Subagent: true}, {CostUSD: 4}} {
					r.agent.SendFrom("a2db4d4e510b4de55", map[string]any{"sessionUpdate": "tool_call", "toolCallId": "toolu_1", "title": "sleep 20"})
					pass(time.Second)
					if turn := r.running(); turn != "" {
						t.Fatalf("the turn %s runs, but only a subagent works", turn)
					}
					finish, worked := make(chan struct{}), make(chan struct{})
					go func() {
						defer close(worked)
						r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
							work(turn)
							turn.Until(finish)
							return own
						})
					}()
					pass(time.Second)
					turn := r.running()
					if turn == "" {
						t.Fatal("the agent works on a subagent's result, and the runner says that no turn runs")
					}
					if busy, ok := r.turn("m2", "And this.").next().(launcherwire.TurnBusy); !ok || busy.Turn != turn {
						t.Fatalf("a message during that turn got %+v, want busy with it", busy)
					}
					close(finish)
					<-worked
					pass(time.Second)
				}
				wantReasons(t, r, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
				if costs := r.costs(); costs[0] != 1 || costs[1] != 2 || costs[2] != 4 {
					t.Fatalf("the turns cost %v dollars, want 1, 2 and 4", costs)
				}
			})
		})
	}
}

func TestAMessageWhileASubagentRunsStartsItsOwnTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.Say("OK")
			return agentruntest.Outcome{CostUSD: 1, Subagent: turn.Text() == "Start a subagent."}
		}
		r.launch()
		r.turn("m1", "Start a subagent.").next()
		pass(time.Second)
		started, ok := r.turn("m2", "And this.").next().(launcherwire.TurnStarted)
		if !ok {
			t.Fatalf("a message while only a subagent works got %+v, want a turn", started)
		}
		pass(time.Second)
		wantPrompts(t, r, "Start a subagent.", "And this.")
		wantReasons(t, r, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
		if ends := r.daemon.ends(); ends[1].Turn != started.Turn || ends[1].CostUSD != 1 {
			t.Fatalf("the second turn ended as %+v, want the turn %s with a cost of 1 dollar", ends[1], started.Turn)
		}
	})
}
