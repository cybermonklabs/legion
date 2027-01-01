package agentrun_test

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const wasCancelled = "A turn of yours was cancelled"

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

// Each way in which the turn after a cancelled one can end. Only a completed turn tells that the agent read the
// words in its prompt, so each other end leaves them for the next prompt, whatever that one is for.
func TestEachPromptNamesTheCancelledCallUntilATurnWithItCompletes(t *testing.T) {
	t.Parallel()
	type play = func(*agentruntest.Turn) agentruntest.Outcome
	const (
		named          = "with the words: "
		goOn           = "Go on with your work where it stopped."
		wasInterrupted = "A turn of yours was interrupted"
	)
	holds := (*agentruntest.Turn).Hold
	completes := func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} }
	fails := func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() }
	tooLong := func(*agentruntest.Turn) agentruntest.Outcome {
		outcome := agentruntest.Overloaded()
		outcome.Terminal = "prompt_too_long"
		return outcome
	}
	dies := func(r *rig) { r.dies(); pass(time.Minute) }
	for name, tc := range map[string]struct {
		plays     []play // the turns after the cancelled one; each turn after these completes
		tries     int
		then      func(r *rig)
		want      []string // the prompts after the cancelled turn
		cancelled int      // how many of the turns after it are cancelled too
	}{
		"it completed": {want: []string{named + goOn, "And on."}},
		"the launcher died in it, twice": {
			plays: []play{holds, holds}, then: func(r *rig) { dies(r); dies(r) },
			want: []string{named + goOn, named + wasInterrupted, named + wasInterrupted, "And on."},
		},
		"the program died in it": {
			plays: []play{holds}, then: func(r *rig) { r.crash(); r.launch() },
			want: []string{named + goOn, named + wasInterrupted, "And on."},
		},
		"it failed": {plays: []play{fails, fails}, tries: 3, want: []string{named + goOn, named + newTry, named + newTry, "And on."}},
		"it failed, and the launcher died before the new try": {
			plays: []play{fails}, tries: 3, then: dies, want: []string{named + goOn, named + newTry, "And on."},
		},
		"it failed for good": {plays: []play{fails}, want: []string{named + goOn, named + "And on."}},
		"the model refused it": {plays: []play{func(*agentruntest.Turn) agentruntest.Outcome {
			return agentruntest.Outcome{Stop: acp.StopReasonRefusal}
		}}, tries: 3, want: []string{named + goOn, named + "And on."}},
		"the conversation got too long, and was compacted": {
			plays: []play{tooLong, func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Compaction("completed")
				return agentruntest.Outcome{}
			}},
			tries: 3, then: func(r *rig) { r.wantCompaction(r.compact(), true, "") },
			want: []string{named + goOn, "/compact", named + "And on."},
		},
		"a person stopped it": {
			plays: []play{holds}, then: func(r *rig) { wantStop(r.t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped) },
			want: []string{named + goOn, "And on."},
		},
		"a message came before the new try": {
			plays: []play{fails}, tries: 3, then: func(r *rig) { r.turn("m2", "A question.").next() },
			want: []string{named + goOn, named + "A question.", "And on."},
		},
		"a message came before the new try, and failed too": {
			plays: []play{fails, fails}, tries: 3, then: func(r *rig) { r.turn("m2", "A question.").next() },
			want: []string{named + goOn, named + "A question.", named + newTry, "And on."},
		},
		"a command came after it failed for good": {
			plays: []play{fails, completes}, then: func(r *rig) { r.turn("m2", "/status") },
			want: []string{named + goOn, "/status", named + "And on."},
		},
		"it was cancelled too": {
			plays: []play{func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Use("WebFetch", "a page", nil)
				return turn.Hold()
			}},
			then: func(r *rig) { pass(time.Hour) },
			want: []string{named + goOn, named + "the tool call `a page` (WebFetch)", "And on."}, cancelled: 1,
		},
		"the next agent has another conversation": {
			plays: []play{holds}, then: func(r *rig) {
				if err := r.end(); err != nil {
					r.t.Fatal(err)
				}
				r.opened = ""
				r.launch()
			},
			want: []string{named + goOn, "And on."},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var turns atomic.Int32
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					after := int(turns.Add(1)) - 2
					if after < 0 {
						turn.Use("Bash", "make deploy", nil)
						turn.Use("WebFetch", "the other page", nil)
						return turn.Hold()
					}
					if after < len(tc.plays) {
						return tc.plays[after](turn)
					}
					return agentruntest.Outcome{}
				})
				r.settings.NewTries = tc.tries
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(time.Hour + time.Second)
				if tc.then != nil {
					tc.then(r)
				}
				pass(time.Minute)
				r.turn("m3", "And on.")
				pass(time.Minute)
				r.turn("m4", "And then.")
				pass(time.Hour)
				prompts, want := r.prompts(), append([]string{"Do it."}, append(tc.want, "And then.")...)
				if len(prompts) != len(want) {
					t.Fatalf("the program got %d prompts, want %d: %q", len(prompts), len(want), prompts)
				}
				for i, prompt := range prompts {
					text, words := strings.CutPrefix(want[i], named)
					if !strings.Contains(prompt, text) {
						t.Errorf("prompt %d is %q, want it to hold %q", i+1, prompt, text)
					}
					for _, word := range []string{"the tool call `make deploy` (Bash)", "within 1h0m0s", "- `the other page`", "If you have read this before"} {
						if strings.Contains(prompt, word) != words {
							t.Errorf("prompt %d is %q, want the words on the cancelled call in it: %v", i+1, prompt, words)
							break
						}
					}
				}
				for i, end := range r.daemon.ends() {
					if (end.Overdue != nil) != (i <= tc.cancelled) {
						t.Errorf("end %d names the call %+v, want one in the end of each cancelled turn alone", i+1, end.Overdue)
					}
				}
			})
		})
	}
}

// The turn of the program ends what the launcher owes, so no new turn starts by itself, and no prompt said the words yet.
func TestTheNextPromptNamesTheCancelledCallWhenATurnOfTheProgramCameFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				turn.Use("Bash", "make deploy", nil)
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
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return worksAtOnce{program, func() {
				r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome {
					return agentruntest.Outcome{Stop: acp.StopReasonRefusal}
				})
			}}
		}
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		r.turn("m2", "A question.").next()
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", "A question.")
		if prompt := r.prompts()[1]; !strings.HasPrefix(prompt, wasCancelled) || !strings.Contains(prompt, "the tool call `make deploy` (Bash)") {
			t.Fatalf("the prompt is %q, want the words on the cancelled call in front", prompt)
		}
	})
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
