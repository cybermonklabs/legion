package agentrun_test

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func (r *rig) costs() (costs []float64) {
	for _, end := range r.daemon.ends() {
		costs = append(costs, end.CostUSD)
	}
	return costs
}

// While a subagent runs, Claude Code says neither that it is idle after a result nor that it works on the subagent's
// end. The first word of that turn can come three seconds after its request.
func TestThereIsAJobOrATurnFromAJobsStartToTheEndOfTheTurnWithItsResult(t *testing.T) {
	t.Parallel()
	const stopped, completed = launcherwire.EndReasonStopped, launcherwire.EndReasonCompleted
	for name, tc := range map[string]struct {
		job  string
		stop bool
		// play is the rest of the turn that starts the job.
		play  func(*agentruntest.Turn) agentruntest.Outcome
		empty bool
		ends  []launcherwire.EndReason
	}{
		"a subagent that ends after the answer": {
			job:  "local_agent",
			play: func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{Subagent: true} },
			ends: []launcherwire.EndReason{completed, completed},
		},
		"a subagent that ends after a stop": {
			job:  "local_agent",
			stop: true,
			play: func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Hold()
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled, Subagent: true}
			},
			ends: []launcherwire.EndReason{stopped, completed},
		},
		"a subagent that ends after a stop with an answer before the request and the result": {
			job:  "local_agent",
			stop: true,
			play: func(turn *agentruntest.Turn) agentruntest.Outcome {
				<-turn.Done()
				turn.Dismiss()
				turn.Request()
				return agentruntest.Outcome{Subagent: true}
			},
			ends: []launcherwire.EndReason{stopped, completed},
		},
		"a command that ends together with another one": {
			job:   "local_bash",
			play:  func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} },
			empty: true,
			ends:  []launcherwire.EndReason{completed, completed, completed},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				read := func() (jobs int, turn bool) {
					kept, err := r.readJournal()
					if err != nil {
						t.Error(err)
						return 0, false
					}
					defer func() { _ = kept.Close() }()
					_, turn = kept.OpenTurn()
					return len(kept.Held()), turn
				}
				var watching atomic.Bool
				var reads, gaps atomic.Int32
				r.watch = func() { // before each change of the journal
					if !watching.Load() {
						return
					}
					reads.Add(1)
					if jobs, turn := read(); jobs == 0 && !turn {
						gaps.Add(1)
					}
				}
				r.agent.Empty = tc.empty
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					r.agent.Jobs(tc.job, "a1")
					return tc.play(turn)
				}
				r.launch()
				r.turn("m1", "Start a job.").next()
				watching.Store(true)
				if tc.stop {
					wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
				}
				pass(time.Second)
				if jobs, turn := read(); jobs != 1 || turn {
					t.Fatalf("the job runs: %d jobs in the journal, and a turn: %t, want the one job alone", jobs, turn)
				}
				r.agent.Jobs(tc.job)
				pass(time.Second)
				if jobs, turn := read(); jobs != 1 || turn {
					t.Fatalf("the model does not have the result yet: %d jobs in the journal, and a turn: %t, want the job", jobs, turn)
				}
				finish, worked := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(worked)
					r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Until(finish)
						return agentruntest.Outcome{}
					})
				}()
				pass(3 * time.Second)
				turn := r.running()
				if turn == "" {
					t.Fatal("the model reads the result, and the daemon sees no turn")
				}
				if jobs, open := read(); jobs != 0 || !open {
					t.Fatalf("the model reads the result: %d jobs in the journal, and a turn: %t, want the turn alone", jobs, open)
				}
				if busy, ok := r.turn("m2", "And this.").next().(launcherwire.TurnBusy); !ok || busy.Turn != turn {
					t.Fatalf("a message while the model reads the result got %+v, want busy with that turn", busy)
				}
				watching.Store(false)
				close(finish)
				<-worked
				pass(time.Second)
				wantReasons(t, r, tc.ends...)
				if reads.Load() == 0 || gaps.Load() != 0 {
					t.Fatalf("in %d of %d reads the journal had neither the job nor a turn", gaps.Load(), reads.Load())
				}
			})
		})
	}
}

func TestATurnForASubagentsEndIsATurnOfItsOwn(t *testing.T) {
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
					turn.Announce("sleep 12")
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
