package agentrun_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const wasCancelled = "Your last turn was cancelled"

func limited(t *testing.T, play func(*agentruntest.Turn) agentruntest.Outcome) *rig {
	r := newRig(t)
	r.settings.Limits = agentrun.CallLimits{Tool: time.Hour, Wait: 4 * time.Hour, Model: 2 * time.Hour}
	r.agent.Play = play
	return r
}

func hangs(r *rig, tool, title string, call *string) func(*agentruntest.Turn) agentruntest.Outcome {
	return func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if turn.Text() != "Do it." {
			return agentruntest.Outcome{}
		}
		*call = turn.Use(tool, title, map[string]any{"command": title})
		return turn.Hold()
	}
}

func (r *rig) cancelCall(turn, call, order string) (bool, error) {
	r.t.Helper()
	cancelled, err := r.daemon.orders().CancelCall(r.t.Context(), r.opened, turn, call, order)
	synctest.Wait()
	return cancelled, err
}

func (r *rig) wantCancelled(turn, call, order string) {
	r.t.Helper()
	if cancelled, err := r.cancelCall(turn, call, order); err != nil || !cancelled {
		r.t.Fatalf("CancelCall = %v, %v, want the turn cancelled", cancelled, err)
	}
}

func TestACallIsOverdueAfterItsOwnLimit(t *testing.T) {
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
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					call = tc.play(turn)
					return turn.Hold()
				})
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(tc.due - time.Second)
				if over := r.daemon.last().Overdue; over != (journal.Overdue{}) {
					t.Fatalf("a second before its limit the call is overdue: %+v", over)
				}
				pass(2 * time.Second)
				over := r.daemon.last().Overdue
				if over.ID != call || over.Name != tc.tool || over.Limit == 0 || r.daemon.last().Turn == "" {
					t.Fatalf("after its limit the state is %+v, want the overdue call %q of %s", r.daemon.last(), call, tc.tool)
				}
			})
		})
	}
}

func TestNoCallIsOverdueWithoutALimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := newRig(t)
		r.agent.Play = hangs(r, "Bash", "make", &call)
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(100 * time.Hour)
		if state := r.daemon.last(); state.Overdue != (journal.Overdue{}) {
			t.Fatalf("the state is %+v, want no overdue call", state)
		}
	})
}

func TestAnOverdueCallThatEndsIsNotCancelled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call, answer := "", make(chan struct{})
		r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			call = turn.Use("Bash", "make", nil)
			<-answer
			turn.Close(call)
			return turn.Hold()
		})
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour + time.Second)
		told := r.daemon.last()
		if told.Overdue.ID != call {
			t.Fatalf("the state is %+v, want the overdue call %s", told, call)
		}
		close(answer)
		synctest.Wait()
		if state := r.daemon.last(); state.Turn != told.Turn || state.Overdue != (journal.Overdue{}) {
			t.Fatalf("after the answer the state is %+v, want the same turn and no overdue call", state)
		}
		if cancelled, err := r.cancelCall(told.Turn, call, "order-1"); err != nil || cancelled {
			t.Fatalf("CancelCall of an ended call = %v, %v, want false", cancelled, err)
		}
		if sent := cancels(r); sent != 0 || r.running() != told.Turn {
			t.Fatalf("the program got %d cancels, and the turn %q runs, want the turn %q untouched", sent, r.running(), told.Turn)
		}
	})
}

func TestAfterTheCancelOneNewTurnNamesTheCall(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		begin func(turn *agentruntest.Turn) string
		due   time.Duration
		want  []string
	}{
		"a tool call": {
			begin: func(turn *agentruntest.Turn) string {
				call := turn.Use("Bash", "make deploy", nil)
				turn.Use("WebFetch", "the other page", nil)
				return call
			},
			due: time.Hour, want: []string{"the tool call `make deploy` (Bash)", "within 1h0m0s", "- `the other page`"},
		},
		"a call of the model": {
			begin: func(*agentruntest.Turn) string { return journal.ModelCall },
			due:   2 * time.Hour, want: []string{"a call of the model", "within 2h0m0s"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				call := ""
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					call = tc.begin(turn)
					return turn.Hold()
				})
				r.daemon.goOn = func(string, journal.Overdue) (string, error) { return "", errDown }
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(tc.due + time.Second)
				turn := r.running()
				r.wantCancelled(turn, call, "order-1")
				pass(time.Minute)
				wantPrompts(t, r, "Do it.")
				if asked := r.daemon.goOnAsked; len(asked) < 2 || asked[0].ID != call || asked[0].Order != "order-1" {
					t.Fatalf("the daemon was asked with %+v, want the call and the order, and asked again", asked)
				}
				if answer := r.turn("m2", "A question.").within(launcherwire.RepeatAfter + time.Second); answer != nil {
					t.Fatalf("a message before the daemon's word got the answer %+v, want none", answer)
				}
				wantPrompts(t, r, "Do it.")
				r.daemon.set(func(d *daemon) { d.goOn = nil })
				pass(10 * time.Minute)
				wantPrompts(t, r, "Do it.", wasCancelled)
				r.turn("m2", "A question.").next()
				pass(time.Minute)
				wantPrompts(t, r, "Do it.", wasCancelled, "A question.")
				prompt := r.prompts()[1]
				for _, want := range tc.want {
					if !strings.Contains(prompt, want) {
						t.Errorf("the prompt is %q, want it to say %q", prompt, want)
					}
				}
				if strings.Contains(prompt, again) || strings.Contains(prompt, "- `make deploy`") {
					t.Errorf("the prompt is %q, want no new start, and the cancelled call once", prompt)
				}
				wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
				if cancels(r) != 1 || r.runs != 1 {
					t.Errorf("the program got %d cancels in %d runs, want one in the same run", cancels(r), r.runs)
				}
				if ends := r.daemon.ends(); ends[0].Turn != turn || ends[1].Conversation != ends[0].Conversation {
					t.Errorf("the ends are %+v, want the cancelled turn first, and the same conversation", ends)
				}
			})
		})
	}
}

func TestNoTurnFollowsACancelThatTheDaemonRefuses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, nil)
		r.agent.Play = hangs(r, "Bash", "make", &call)
		r.daemon.goOn = func(string, journal.Overdue) (string, error) { return "The issue was stopped.", nil }
		r.launch()
		r.turn("m1", "Do it.").next()
		turn := r.running()
		pass(time.Hour + time.Second)
		r.wantCancelled(turn, call, "order-1")
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		if asked := len(r.daemon.goOnAsked); asked != 1 {
			t.Fatalf("the daemon was asked %d times, want once", asked)
		}
		kept, err := r.readJournal()
		if err != nil {
			t.Fatal(err)
		}
		if end, _ := kept.End(turn); end.Waived != "The issue was stopped." {
			t.Fatalf("the journal has the end %+v, want the refusal in it", end)
		}
		r.dies()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		r.turn("m2", "A question.").next()
		wantPrompts(t, r, "Do it.", "A question.")
	})
}

func TestTheQuestionAfterACancelOutlivesARestart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, nil)
		r.agent.Play = hangs(r, "Bash", "make", &call)
		r.daemon.goOn = func(string, journal.Overdue) (string, error) { return "", errDown }
		r.launch()
		r.turn("m1", "Do it.").next()
		turn := r.running()
		pass(time.Hour + time.Second)
		r.wantCancelled(turn, call, "order-1")
		r.dies()
		pass(time.Minute)
		if state := r.daemon.last(); state.Conversation != r.opened || state.Turn != "" {
			t.Fatalf("the new run told the state %+v, want its conversation and no turn", state)
		}
		wantPrompts(t, r, "Do it.")
		r.daemon.set(func(d *daemon) {
			if last := d.goOnAsked[len(d.goOnAsked)-1]; last.Order != "order-1" || last.ID != call {
				t.Errorf("the new run asked with %+v, want the order and the call from before", last)
			}
			d.goOn = nil
		})
		pass(10 * time.Minute)
		wantPrompts(t, r, "Do it.", wasCancelled)
		if prompt := r.prompts()[1]; !strings.Contains(prompt, "the tool call `make` (Bash)") || !strings.Contains(prompt, again) {
			t.Fatalf("the prompt is %q, want the call and the new start", prompt)
		}
		r.dies()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", wasCancelled)
	})
}

func TestAProgramThatIgnoresTheCancelIsEnded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, nil)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				call = turn.Use("Bash", "make", nil)
				turn.Hold()
				time.Sleep(time.Minute)
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		turn := r.running()
		pass(time.Hour + time.Second)
		if cancelled, err := r.cancelCall(turn, call, "order-1"); cancelled || !errors.Is(err, agentrun.ErrNotKnown) {
			t.Fatalf("CancelCall = %v, %v, want ErrNotKnown", cancelled, err)
		}
		if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
		}
		r.launch()
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", wasCancelled)
		wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted)
	})
}

func TestAStopCountsMoreThanTheCancelOfACall(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"the stop", "the cancel"} {
		t.Run(first+" comes first", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				call, free := "", make(chan struct{})
				r := limited(t, nil)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					call = turn.Use("Bash", "make", nil)
					outcome := turn.Hold()
					<-free
					return outcome
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				turn := r.running()
				pass(time.Hour + time.Second)
				cancelled := make(chan bool, 1)
				order := func() {
					go func() {
						done, _ := r.daemon.orders().CancelCall(t.Context(), r.opened, turn, call, "order-1")
						cancelled <- done
					}()
					synctest.Wait()
				}
				if first == "the cancel" {
					order()
				}
				stopped := r.stopTurn(turn)
				if first == "the stop" {
					order()
				}
				close(free)
				wantStop(t, stopped.next(), launcherwire.StopOutcomeStopped)
				if <-cancelled {
					t.Error("the order says that it cancelled the turn that a person stopped")
				}
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
				wantReasons(t, r, launcherwire.EndReasonStopped)
				if asked := len(r.daemon.goOnAsked); asked != 0 {
					t.Errorf("the daemon was asked %d times whether the agent may go on, want never", asked)
				}
			})
		})
	}
}

func TestALateOrderCancelsNoOtherTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call, free := "", make(chan struct{})
		r := limited(t, nil)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				call = turn.Use("Bash", "make", nil)
				turn.Until(free)
				return agentruntest.Outcome{}
			}
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		turn := r.running()
		pass(time.Hour + time.Second)
		close(free)
		synctest.Wait()
		r.turn("m2", "The next work.").next()
		later := r.running()
		if later == "" || later == turn {
			t.Fatalf("the turn %q runs after %q, want the next one", later, turn)
		}
		if cancelled, err := r.cancelCall(turn, call, "order-1"); err != nil || cancelled {
			t.Fatalf("CancelCall of the turn before = %v, %v, want false", cancelled, err)
		}
		if cancelled, err := r.cancelCall(later, call, "order-2"); err != nil || cancelled {
			t.Fatalf("CancelCall of a turn without an overdue call = %v, %v, want false", cancelled, err)
		}
		if _, err := r.daemon.orders().CancelCall(t.Context(), "another conversation", later, call, "order-3"); !errors.Is(err, agentrun.ErrStale) {
			t.Fatalf("CancelCall for another conversation = %v, want ErrStale", err)
		}
		if r.running() != later || cancels(r) != 0 {
			t.Fatalf("the turn %q runs after %d cancels, want %q untouched", r.running(), cancels(r), later)
		}
	})
}

func TestTheSameOrderAgainCancelsOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call, free := "", make(chan struct{})
		r := limited(t, nil)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "Do it." {
				return agentruntest.Outcome{}
			}
			call = turn.Use("Bash", "make", nil)
			outcome := turn.Hold()
			<-free
			return outcome
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		turn := r.running()
		pass(time.Hour + time.Second)
		answers := make(chan bool, 2)
		for _, order := range []string{"order-1", "order-2"} {
			go func() {
				done, _ := r.daemon.orders().CancelCall(t.Context(), r.opened, turn, call, order)
				answers <- done
			}()
			synctest.Wait()
		}
		close(free)
		if first, second := <-answers, <-answers; !first || !second {
			t.Fatalf("the two orders were answered with %v and %v, want both cancelled", first, second)
		}
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", wasCancelled)
		orders := []string{}
		for _, asked := range r.daemon.goOnAsked {
			orders = append(orders, asked.Order)
		}
		if !slices.Equal(orders, []string{"order-1"}) {
			t.Fatalf("the daemon was asked for the orders %q, want the first one once", orders)
		}
	})
}

func TestAnOverdueCallInATurnOfTheProgramIsCancelledToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return agentruntest.Outcome{}
		})
		r.launch()
		call := ""
		go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
			call = turn.Use("Bash", "make", nil)
			return turn.Hold()
		})
		pass(time.Hour + time.Second)
		told := r.daemon.last()
		if told.Overdue.ID != call || call == "" {
			t.Fatalf("the state is %+v, want the overdue call %q of the program's own turn", told, call)
		}
		r.wantCancelled(told.Turn, call, "order-1")
		pass(time.Minute)
		wantPrompts(t, r, wasCancelled)
		wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted)
	})
}

func TestACallOfASubagentIsNoCallOfTheTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			call = turn.Use("Agent", "a child", nil)
			return turn.Hold()
		})
		r.launch()
		r.turn("m1", "Do it.").next()
		r.agent.Send(map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "toolu_child", "status": "pending", "kind": "execute", "title": "make",
			"_meta": map[string]any{"claudeCode": map[string]any{"toolName": "Bash", "parentToolUseId": call}},
		})
		pass(4*time.Hour - time.Second)
		if over := r.daemon.last().Overdue; over != (journal.Overdue{}) {
			t.Fatalf("the overdue call is %+v, want none while the subagent may run", over)
		}
		pass(2 * time.Second)
		if over := r.daemon.last().Overdue; over.ID != call {
			t.Fatalf("the overdue call is %+v, want the wait for the subagent", over)
		}
	})
}

type runsBeside struct{ agentrun.Program }

func (runsBeside) Call(acpclient.Update) agentrun.ToolCall { return agentrun.ToolCall{Beside: true} }

func TestACommandThatRunsBesideTheTurnHoldsNothingUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			call = turn.Use("exec_command", "make", nil)
			return turn.Hold()
		})
		r.wrap = func(program agentrun.Program) agentrun.Program { return runsBeside{program} }
		r.launch()
		r.turn("m1", "Do it.").next()
		for range 7 {
			pass(17 * time.Minute)
			r.agent.Send(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": call, "_meta": map[string]any{"terminal_output_delta": map[string]any{"data": "a line"}}})
		}
		synctest.Wait()
		if over := r.daemon.last().Overdue; over != (journal.Overdue{}) {
			t.Fatalf("the overdue call is %+v after 1 hour and 59 minutes, want none", over)
		}
		pass(2 * time.Minute)
		if over := r.daemon.last().Overdue; over.Name != journal.ModelCall {
			t.Fatalf("the overdue call is %+v, want the one of the model, which the output of a command does not hide", over)
		}
	})
}

func TestAJobThatTheCancelEndedIsSaidInTheNewTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, nil)
		r.agent.Play = hangs(r, "Bash", "make", &call)
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return jobs{Program: program, script: &script{}, running: &[]agentrun.Job{}}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		turn := r.running()
		pass(time.Hour + time.Second)
		r.daemon.goOn = func(string, journal.Overdue) (string, error) { return "", errDown }
		r.wantCancelled(turn, call, "order-1")
		r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"job": map[string]any{"id": "job:1", "name": "subagent `a child`", "quiet": true}}})
		synctest.Wait()
		r.daemon.set(func(d *daemon) { d.goOn = nil })
		pass(10 * time.Minute)
		wantPrompts(t, r, "Do it.", wasCancelled)
		if prompt := r.prompts()[1]; !strings.Contains(prompt, agentrun.StoppedNote+"subagent `a child`") {
			t.Fatalf("the prompt is %q, want it to name the job that the cancel ended", prompt)
		}
	})
}
