package agentrun_test

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const (
	wasCancelled      = "Your last turn was cancelled"
	wasCancelledAgain = "A turn of yours was cancelled"
)

func limited(t *testing.T, play func(*agentruntest.Turn) agentruntest.Outcome) *rig {
	r := newRig(t)
	r.settings.Limits = agentrun.CallLimits{Tool: time.Hour, Wait: 4 * time.Hour, Model: 2 * time.Hour}
	r.agent.Play = play
	return r
}

// does plays begin in the turn of "Do it.", which then lasts until somebody cancels it, and ends each other
// turn at once.
func does(begin func(turn *agentruntest.Turn)) func(*agentruntest.Turn) agentruntest.Outcome {
	return func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if turn.Text() != "Do it." {
			return agentruntest.Outcome{}
		}
		begin(turn)
		return turn.Hold()
	}
}

func (r *rig) wantNoCancel(when string) {
	r.t.Helper()
	synctest.Wait()
	if sent := cancels(r); sent != 0 {
		r.t.Fatalf("%s the program got %d cancels, want none", when, sent)
	}
}

func (r *rig) wantCancelFor(call, name string) {
	r.t.Helper()
	synctest.Wait()
	ends := r.daemon.ends()
	if sent := cancels(r); sent != 1 || len(ends) == 0 {
		r.t.Fatalf("the program got %d cancels, and %d turns ended, want one cancel and its end", sent, len(ends))
	}
	if over := ends[0].Overdue; ends[0].Reason != launcherwire.EndReasonInterrupted || over == nil || over.ID != call || over.Name != name || over.Limit == 0 {
		r.t.Fatalf("the daemon got the end %+v with the call %+v, want an interrupted turn and the call %q of %s", ends[0], over, call, name)
	}
}

func TestATurnIsCancelledAtTheLimitOfItsCall(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		play func(turn *agentruntest.Turn) string
		tool string
		due  time.Duration
	}{
		"a tool call": {
			play: func(turn *agentruntest.Turn) string {
				return turn.Use("Bash", "make", map[string]any{"command": "make"})
			},
			tool: "Bash", due: time.Hour,
		},
		"a tool call with a shorter deadline": {
			play: func(turn *agentruntest.Turn) string {
				return turn.Use("Bash", "make", map[string]any{"command": "make", "timeout": 600000})
			},
			tool: "Bash", due: time.Hour,
		},
		"a tool call with a longer deadline": {
			play: func(turn *agentruntest.Turn) string {
				return turn.Use("Bash", "make", map[string]any{"command": "make", "timeout": 6 * 3600 * 1000})
			},
			tool: "Bash", due: 6*time.Hour + 5*time.Minute,
		},
		"a wait for a subagent": {
			play: func(turn *agentruntest.Turn) string {
				return turn.Use("Agent", "a child", map[string]any{"prompt": "Look."})
			},
			tool: "Agent", due: 4 * time.Hour,
		},
		"a wait for a job": {
			play: func(turn *agentruntest.Turn) string {
				return turn.Use("TaskOutput", "a job", map[string]any{"block": true, "timeout": 600000})
			},
			tool: "TaskOutput", due: 4 * time.Hour,
		},
		"a tool call beside a wait": {
			play: func(turn *agentruntest.Turn) string {
				turn.Use("Agent", "a child", nil)
				return turn.Use("mcp__db__query", "a query", nil)
			},
			tool: "mcp__db__query", due: time.Hour,
		},
		"a call of the model": {
			play: func(*agentruntest.Turn) string { return journal.ModelCall },
			tool: journal.ModelCall, due: 2 * time.Hour,
		},
		"a call of the model after a tool call": {
			play: func(turn *agentruntest.Turn) string {
				call := turn.Use("Bash", "make", nil)
				time.Sleep(50 * time.Minute)
				turn.Close(call)
				return journal.ModelCall
			},
			tool: journal.ModelCall, due: 50*time.Minute + 2*time.Hour,
		},
		"a call of the model that wrote something": {
			play: func(turn *agentruntest.Turn) string {
				time.Sleep(90 * time.Minute)
				turn.Say("I think")
				return journal.ModelCall
			},
			tool: journal.ModelCall, due: 90*time.Minute + 2*time.Hour,
		},
		"many short calls": {
			play: func(turn *agentruntest.Turn) string {
				for range 10 {
					call := turn.Use("Bash", "make", nil)
					time.Sleep(50 * time.Minute)
					turn.Close(call)
				}
				return turn.Use("Bash", "make", nil)
			},
			tool: "Bash", due: 500*time.Minute + time.Hour,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				call := ""
				r := limited(t, does(func(turn *agentruntest.Turn) { call = tc.play(turn) }))
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(tc.due - time.Second)
				r.wantNoCancel("a second before the limit")
				pass(2 * time.Second)
				r.wantCancelFor(call, tc.tool)
			})
		})
	}
}

func TestNoTurnIsCancelledWithoutALimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = does(func(turn *agentruntest.Turn) { turn.Use("Bash", "make", nil) })
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(100 * time.Hour)
		r.wantNoCancel("after 100 hours")
	})
}

func TestOneNewTurnNamesTheCancelledCallAlsoWhileTheDaemonIsDown(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		begin func(turn *agentruntest.Turn)
		due   time.Duration
		want  []string
	}{
		"a tool call": {
			begin: func(turn *agentruntest.Turn) {
				turn.Use("Bash", "make deploy", nil)
				turn.Use("WebFetch", "the other page", nil)
			},
			due: time.Hour, want: []string{"the tool call `make deploy` (Bash)", "within 1h0m0s", "- `the other page`"},
		},
		"a call of the model": {
			begin: func(*agentruntest.Turn) {},
			due:   2 * time.Hour, want: []string{"a call of the model", "within 2h0m0s"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := limited(t, does(tc.begin))
				r.launch()
				r.turn("m1", "Do it.").next()
				turn := r.running()
				r.daemon.set(func(d *daemon) { d.down = true })
				pass(tc.due + time.Minute)
				wantPrompts(t, r, "Do it.", wasCancelled)
				prompt := r.prompts()[1]
				for _, want := range tc.want {
					if !strings.Contains(prompt, want) {
						t.Errorf("the prompt is %q, want it to say %q", prompt, want)
					}
				}
				if strings.Contains(prompt, again) || strings.Contains(prompt, "- `make deploy`") {
					t.Errorf("the prompt is %q, want no new start, and the cancelled call once", prompt)
				}
				r.daemon.set(func(d *daemon) { d.down = false })
				pass(10 * time.Minute)
				r.turn("m2", "A question.").next()
				pass(time.Minute)
				wantPrompts(t, r, "Do it.", wasCancelled, "A question.")
				wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
				if cancels(r) != 1 || r.runs != 1 {
					t.Errorf("the program got %d cancels in %d runs, want one in the same run", cancels(r), r.runs)
				}
				ends := r.daemon.ends()
				if ends[0].Turn != turn || ends[0].Overdue == nil || ends[1].Overdue != nil || ends[1].Conversation != ends[0].Conversation {
					t.Errorf("the ends are %+v, want the cancelled turn with its call first, and then the same conversation", ends)
				}
			})
		})
	}
}

func TestATurnThatEndsAsCompletedAfterTheCancelIsOverOnlyWhenTheCallWasAnswered(t *testing.T) {
	t.Parallel()
	const completed, interrupted = launcherwire.EndReasonCompleted, launcherwire.EndReasonInterrupted
	for name, tc := range map[string]struct {
		tool     bool
		answered func(turn *agentruntest.Turn, call string)
		due      time.Duration
	}{
		"the tool call is still open":  {tool: true, due: time.Hour},
		"the tool call was answered":   {tool: true, due: time.Hour, answered: (*agentruntest.Turn).Answer},
		"the model said nothing more":  {due: 2 * time.Hour},
		"the model answered after all": {due: 2 * time.Hour, answered: func(turn *agentruntest.Turn, _ string) { turn.Say("Here it is.") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					var call string
					if tc.tool {
						call = turn.Use("Bash", "make", nil)
					}
					<-turn.Done()
					if tc.answered != nil {
						tc.answered(turn, call)
					}
					return agentruntest.Outcome{}
				})
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(tc.due + time.Minute)
				if sent := cancels(r); sent != 1 {
					t.Fatalf("the program got %d cancels, want one", sent)
				}
				if tc.answered != nil {
					wantPrompts(t, r, "Do it.")
					wantReasons(t, r, completed)
				} else {
					wantPrompts(t, r, "Do it.", wasCancelled)
					wantReasons(t, r, interrupted, completed)
				}
				if over := r.daemon.ends()[0].Overdue; (over == nil) != (tc.answered != nil) {
					t.Errorf("the end of the turn names the call %+v, want one only when it has no answer", over)
				}
			})
		})
	}
}

func TestAProgramThatIgnoresTheCancelIsEndedAndTheNextRunGoesOnOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				turn.Use("Bash", "make", nil)
				turn.Hold()
				time.Sleep(time.Minute)
			}
			return agentruntest.Outcome{}
		})
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour + time.Second)
		if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
		}
		r.launch()
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", wasCancelled)
		if prompt := r.prompts()[1]; !strings.Contains(prompt, "the tool call `make` (Bash)") || !strings.Contains(prompt, again) {
			t.Fatalf("the prompt is %q, want the call and the new start", prompt)
		}
		wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted)
		r.dies()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", wasCancelled)
	})
}

// Nobody knows whether the agent read the words of a turn that was cut, so the next turn says them again.
func TestTheNextTurnNamesTheCancelledCallAgainWhenTheNewTurnWasCut(t *testing.T) {
	t.Parallel()
	for name, cut := range map[string]func(*rig){
		"the launcher died": (*rig).dies,
		"the program died":  func(r *rig) { r.crash(); r.launch() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var turns atomic.Int32
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turns.Add(1) {
					case 1:
						turn.Use("Bash", "make deploy", nil)
					case 4:
						return agentruntest.Outcome{}
					}
					return turn.Hold()
				})
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(time.Hour + time.Minute)
				wantPrompts(t, r, "Do it.", wasCancelled)
				for range 2 {
					cut(r)
					pass(time.Minute)
				}
				wantPrompts(t, r, "Do it.", wasCancelled, wasCancelledAgain, wasCancelledAgain)
				for _, prompt := range r.prompts()[2:] {
					for _, want := range []string{"the tool call `make deploy` (Bash)", "within 1h0m0s", "you can have read this before", again} {
						if !strings.Contains(prompt, want) {
							t.Errorf("the prompt is %q, want it to say %q", prompt, want)
						}
					}
				}
				const interrupted = launcherwire.EndReasonInterrupted
				wantReasons(t, r, interrupted, interrupted, interrupted, launcherwire.EndReasonCompleted)
				for i, end := range r.daemon.ends() {
					if (end.Overdue != nil) != (i == 0) {
						t.Errorf("end %d names the call %+v, want the call in the end of the cancelled turn alone", i, end.Overdue)
					}
				}
			})
		})
	}
}

func TestAStopCountsMoreThanTheCancelOfACall(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"the stop", "the cancel"} {
		t.Run(first+" comes first", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				free := make(chan struct{})
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					turn.Use("Bash", "make", nil)
					outcome := turn.Hold()
					<-free
					return outcome
				})
				r.launch()
				r.turn("m1", "Do it.").next()
				turn := r.running()
				pass(time.Hour - time.Second)
				if first == "the cancel" {
					pass(2 * time.Second)
				}
				stopped := r.stopTurn(turn)
				pass(2 * time.Second)
				close(free)
				wantStop(t, stopped.next(), launcherwire.StopOutcomeStopped)
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
				wantReasons(t, r, launcherwire.EndReasonStopped)
				if end := r.daemon.ends()[0]; end.Overdue != nil {
					t.Errorf("the end names the call %+v, want none: a person stopped the turn", end.Overdue)
				}
			})
		})
	}
}

func TestATurnOfTheProgramIsCancelledToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, does(nil))
		r.launch()
		go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
			call = turn.Use("Bash", "make", nil)
			return turn.Hold()
		})
		pass(time.Hour + time.Minute)
		r.wantCancelFor(call, "Bash")
		wantPrompts(t, r, wasCancelled)
		wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted)
	})
}

func TestATurnOfTheProgramWhoseCallWasAnsweredAfterTheCancelIsOver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := limited(t, does(nil))
		r.launch()
		go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
			call := turn.Use("Bash", "make", nil)
			<-turn.Done()
			turn.Answer(call)
			return agentruntest.Outcome{}
		})
		pass(time.Hour + time.Minute)
		if sent := cancels(r); sent != 1 {
			t.Fatalf("the program got %d cancels, want one", sent)
		}
		wantPrompts(t, r)
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		if over := r.daemon.ends()[0].Overdue; over != nil {
			t.Errorf("the end of the turn names the call %+v, want none: it has its answer", over)
		}
	})
}

func TestACallOfASubagentIsNoCallOfTheTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, does(func(turn *agentruntest.Turn) { call = turn.Use("Agent", "a child", nil) }))
		r.launch()
		r.turn("m1", "Do it.").next()
		r.agent.Send(map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "toolu_child", "status": "pending", "kind": "execute", "title": "make",
			"_meta": map[string]any{"claudeCode": map[string]any{"toolName": "Bash", "parentToolUseId": call}},
		})
		pass(4*time.Hour - time.Second)
		r.wantNoCancel("while the subagent may run")
		pass(2 * time.Second)
		r.wantCancelFor(call, "Agent")
	})
}

type runsBeside struct{ agentrun.Program }

func (runsBeside) Call(acpclient.Update) agentrun.ToolCall { return agentrun.ToolCall{Beside: true} }

func TestACommandThatRunsBesideTheTurnHoldsNothingUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, does(func(turn *agentruntest.Turn) { call = turn.Use("exec_command", "make", nil) }))
		r.wrap = func(program agentrun.Program) agentrun.Program { return runsBeside{program} }
		r.launch()
		r.turn("m1", "Do it.").next()
		for range 7 {
			pass(17 * time.Minute)
			r.agent.Send(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": call, "_meta": map[string]any{"terminal_output_delta": map[string]any{"data": "a line"}}})
		}
		r.wantNoCancel("after 1 hour and 59 minutes")
		pass(2 * time.Minute)
		r.wantCancelFor(journal.ModelCall, journal.ModelCall)
	})
}

func TestAJobThatTheCancelEndedIsSaidInTheNewTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := limited(t, nil)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "Do it." {
				return agentruntest.Outcome{}
			}
			turn.Use("Bash", "make", nil)
			outcome := turn.Hold()
			r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"job": map[string]any{"id": "job:1", "name": "subagent `a child`", "quiet": true}}})
			return outcome
		}
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return jobs{Program: program, script: &script{}, running: &[]agentrun.Job{}}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour + time.Minute)
		wantPrompts(t, r, "Do it.", wasCancelled)
		if prompt := r.prompts()[1]; !strings.Contains(prompt, agentrun.StoppedNote+"subagent `a child`") {
			t.Fatalf("the prompt is %q, want it to name the job that the cancel ended", prompt)
		}
	})
}
