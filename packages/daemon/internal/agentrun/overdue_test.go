package agentrun_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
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

func begins(begin func(turn *agentruntest.Turn)) func(*agentruntest.Turn) agentruntest.Outcome {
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
				r := limited(t, begins(func(turn *agentruntest.Turn) { call = tc.play(turn) }))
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
		r.agent.Play = begins(func(turn *agentruntest.Turn) { turn.Use("Bash", "make", nil) })
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(100 * time.Hour)
		r.wantNoCancel("after 100 hours")
	})
}

func TestOneNewTurnNamesTheCancelledCallAlsoWhileTheDaemonIsDown(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		begin      func(turn *agentruntest.Turn)
		controller bool
		due        time.Duration
		want       []string
	}{
		"a tool call": {
			begin: func(turn *agentruntest.Turn) {
				turn.Use("Bash", "make deploy", nil)
				turn.Use("WebFetch", "the other page", nil)
			},
			due: time.Hour, want: []string{"the tool call `make deploy` (Bash)", "within 1h0m0s", "- `the other page`"},
		},
		"a controller's tool call": {
			controller: true,
			begin: func(turn *agentruntest.Turn) {
				turn.Use("Bash", "read the project board", nil)
				turn.Use("WebFetch", "read the release", nil)
			},
			due: 37 * time.Minute, want: []string{"`read the project board` (Bash)", "within 37m0s", "- `read the release`"},
		},
		"a call of the model": {
			begin: func(*agentruntest.Turn) {},
			due:   2 * time.Hour, want: []string{"a call of the model", "within 2h0m0s"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := limited(t, begins(tc.begin))
				if tc.controller {
					r.settings.Agent = agentrun.Agent{Role: "controller"}
					r.settings.RoleType = "controller"
					r.settings.Limits.Tool = tc.due
				}
				r.launch()
				conversation := r.opened
				r.turn("m1", "Do it.").next()
				turn := r.running()
				r.daemon.set(func(d *daemon) { d.down = true })
				pass(tc.due - time.Second)
				r.wantNoCancel("a second before the limit with the daemon down")
				pass(time.Second)
				if len(r.daemon.ends()) != 0 {
					t.Fatal("the daemon took a turn end during the outage")
				}
				wantPrompts(t, r, "Do it.", wasCancelled)
				if shown := r.agent.Shown(conversation); len(shown) != 2 || shown[0] != "Do it." || !strings.Contains(shown[1], wasCancelled) {
					t.Fatalf("conversation %s shows %q, want the original prompt and one recovery during the outage", conversation, shown)
				}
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
	for _, role := range []string{"implementer", "architect"} {
		t.Run(role, func(t *testing.T) {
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
				r.settings.Agent.Role, r.settings.RoleType = role, role
				r.launch()
				conversation := r.opened
				r.turn("m1", "Do it.").next()
				r.daemon.set(func(d *daemon) { d.down = true })
				output := r.host.process.out
				pass(time.Hour + 19*time.Second)
				select {
				case <-output:
					t.Fatal("the program's connection closed before 20 seconds of cancellation")
				default:
				}
				wantPrompts(t, r, "Do it.")
				pass(time.Second)
				select {
				case _, open := <-output:
					if open {
						t.Fatal("the program's connection was still open after 20 seconds of cancellation")
					}
				default:
					t.Fatal("the program's connection was still open after 20 seconds of cancellation")
				}
				if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
					t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
				}
				r.daemon.set(func(d *daemon) { d.down = false })
				// Hold the program's initial turn until admission is closed.
				finish := make(chan struct{})
				r.worksFirst(finish)
				r.launch()
				pass(time.Second)
				closeAdmission(t, r)
				close(finish)
				pass(time.Minute)
				wantPrompts(t, r, "Do it.")
				reasons := []launcherwire.EndReason{launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted}
				wantReasons(t, r, reasons...)
				openAdmission(t, r)
				pass(4 * time.Minute)
				want := []string{"Do it.", wasCancelled}
				reasons = append(reasons, launcherwire.EndReasonCompleted)
				if role == "implementer" {
					want = append(want, asksStart)
					reasons = append(reasons, launcherwire.EndReasonCompleted)
				}
				wantPrompts(t, r, want...)
				if prompt := r.prompts()[1]; !strings.Contains(prompt, "the tool call `make` (Bash)") || !strings.Contains(prompt, again) {
					t.Fatalf("the prompt is %q, want the call and the new start", prompt)
				}
				if got := r.opened; got != conversation {
					t.Fatalf("the next run opened %q, want it to resume %q", got, conversation)
				}
				wantReasons(t, r, reasons...)
				r.dies()
				pass(time.Hour)
				wantPrompts(t, r, want...)
			})
		})
	}
}

const (
	words    = wasCancelled + ", because one call in it did not end: the tool call `make deploy` (Bash)"
	workOn   = "Go on with your work where it broke off."
	wasCut   = "A turn of yours was interrupted"
	question = "A question."
)

func showsItsPromptFirst(turn *agentruntest.Turn) agentruntest.Outcome {
	turn.Show()
	for over := time.After(10 * time.Second); ; {
		select {
		case message := <-turn.Steers():
			turn.ShowSteered(message)
		case <-over:
			return agentruntest.Outcome{}
		}
	}
}

func wantReads(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("there are %d texts, want %d: %q", len(got), len(want), got)
	}
	for i, text := range got {
		rest, named := strings.CutPrefix(want[i], words)
		if strings.HasPrefix(text, words) != named || strings.Contains(text, "make deploy") != named || !strings.Contains(text, rest) {
			t.Errorf("text %d is %q, want %q, and the message about the cancelled call in front of it: %v", i+1, text, rest, named)
		}
		if named && (!strings.Contains(text, "within 1h0m0s") || !strings.Contains(text, "- `the other page`")) {
			t.Errorf("text %d is %q, want the limit and the other open call", i+1, text)
		}
	}
}

func TestTheAgentReadsOnceWhichCallWasCancelledWhateverComesNext(t *testing.T) {
	t.Parallel()
	type play = func(*agentruntest.Turn) agentruntest.Outcome
	shows := func(then play) play {
		return func(turn *agentruntest.Turn) agentruntest.Outcome { turn.Show(); return then(turn) }
	}
	hangs := (*agentruntest.Turn).Hold
	holds := shows(hangs)
	completes := shows(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} })
	fails := shows(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
	tooLong := shows(func(*agentruntest.Turn) agentruntest.Outcome {
		outcome := agentruntest.Overloaded()
		outcome.Terminal = "prompt_too_long"
		return outcome
	})
	dies := func(r *rig) { r.dies(); pass(time.Minute) }
	stops := func(r *rig) { wantStop(r.t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped) }
	for name, tc := range map[string]struct {
		plays          []play
		tries, refuses int
		silent, deaf   bool
		then           func(r *rig)
		prompts, reads []string
		cancelled      int
	}{
		"it completed": {prompts: []string{words + workOn, "And on."}},
		"the launcher died in it, twice": {
			plays: []play{holds, holds}, then: func(r *rig) { dies(r); dies(r) },
			prompts: []string{words + workOn, wasCut, wasCut, "And on."},
		},
		"the launcher died before the program read it": {
			plays: []play{hangs}, then: dies, prompts: []string{words + workOn, words + wasCut, "And on."},
			reads: []string{words + wasCut, "And on."},
		},
		"the program died in it": {
			plays: []play{holds}, then: func(r *rig) { r.crash(); r.launch() },
			prompts: []string{words + workOn, wasCut, "And on."},
		},
		"it failed": {plays: []play{fails, fails}, tries: 3, prompts: []string{words + workOn, newTry, newTry, "And on."}},
		"it failed before the program read it": {
			refuses: 2, tries: 3, prompts: []string{words + workOn, words + workOn, words + workOn, "And on."},
			reads: []string{words + workOn, "And on."},
		},
		"it failed, and the launcher died before the new try": {
			plays: []play{fails}, tries: 3, then: dies, prompts: []string{words + workOn, newTry, "And on."},
		},
		"it failed before the program read it, and the launcher died before the new try": {
			refuses: 1, tries: 3, then: dies, prompts: []string{words + workOn, words + newTry, "And on."},
			reads: []string{words + newTry, "And on."},
		},
		"it failed for good": {plays: []play{fails}, prompts: []string{words + workOn, "And on."}},
		"it failed for good before the program read it": {
			refuses: 1, prompts: []string{words + workOn, "And on."}, reads: []string{"And on.", words},
		},
		"it failed for good before the program read it, and the program takes no message in a turn": {
			refuses: 1, deaf: true, prompts: []string{words + workOn, "And on.", words + workOn}, reads: []string{"And on.", words + workOn},
		},
		"the model refused it": {plays: []play{shows(func(*agentruntest.Turn) agentruntest.Outcome {
			return agentruntest.Outcome{Stop: acp.StopReasonRefusal}
		})}, tries: 3, prompts: []string{words + workOn, "And on."}},
		"the conversation got too long, and was compacted": {
			plays: []play{tooLong, shows(func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Compaction("completed")
				return agentruntest.Outcome{}
			})},
			tries: 3, then: func(r *rig) { r.wantCompaction(r.compact(), true, "") },
			prompts: []string{words + workOn, "/compact", "And on."}, reads: []string{words + workOn, "/compact", "And on.", words},
		},
		"a person stopped it": {plays: []play{holds}, then: stops, prompts: []string{words + workOn, "And on."}},
		"a person stopped it before the program read it": {
			plays: []play{func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold().WithoutRow() }}, silent: true, then: stops,
			prompts: []string{words + workOn, "And on."}, reads: []string{"And on.", words},
		},
		"a message came before the new try": {
			plays: []play{fails}, tries: 3, then: func(r *rig) { r.turn("m2", question).next() },
			prompts: []string{words + workOn, question, "And on."},
		},
		"a message came before the new try, and failed too": {
			plays: []play{fails, fails}, tries: 3, then: func(r *rig) { r.turn("m2", question).next() },
			prompts: []string{words + workOn, question, newTry, "And on."},
		},
		"a command came after it failed for good": {
			plays: []play{fails, completes}, then: func(r *rig) { r.turn("m2", "/status") },
			prompts: []string{words + workOn, "/status", "And on."},
		},
		"it was cancelled too": {
			plays: []play{shows(func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Use("WebFetch", "a page", nil)
				return turn.Hold()
			})},
			then:    func(r *rig) { pass(time.Hour) },
			prompts: []string{words + workOn, wasCancelled + ", because one call in it did not end: the tool call `a page` (WebFetch)", "And on."}, cancelled: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var turns, refused atomic.Int32
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					after := int(turns.Add(1)) - 2
					switch {
					case after < 0:
						turn.Show()
						turn.Use("Bash", "make deploy", nil)
						turn.Use("WebFetch", "the other page", nil)
						return turn.Hold()
					case after < len(tc.plays):
						return tc.plays[after](turn)
					}
					return showsItsPromptFirst(turn)
				})
				r.agent.Steering, r.agent.Unshown = !tc.deaf, true
				r.agent.Refuse = func(prompt string) *acp.RequestError {
					if strings.Contains(prompt, wasCancelled) && int(refused.Add(1)) <= tc.refuses {
						return agentruntest.Overloaded().Error
					}
					return nil
				}
				if tc.silent {
					r.wrap = func(program agentrun.Program) agentrun.Program {
						return jobs{program, &script{silent: true}, new([]agentrun.Job)}
					}
				}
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
				if tc.reads == nil {
					tc.reads = tc.prompts
				}
				wantReads(t, r.prompts(), append(append([]string{"Do it."}, tc.prompts...), "And then.")...)
				wantReads(t, r.agent.Shown(r.opened), append(append([]string{"Do it."}, tc.reads...), "And then.")...)
				for i, end := range r.daemon.ends() {
					if (end.Overdue != nil) != (i <= tc.cancelled) {
						t.Errorf("end %d names the call %+v, want one in the end of each cancelled turn alone", i+1, end.Overdue)
					}
				}
			})
		})
	}
}

func TestTheTurnAfterACancelledCallWaitsForTheGateToOpen(t *testing.T) {
	t.Parallel()
	for name, closes := range map[string]time.Duration{
		"closed before the cancel":                          time.Minute,
		"closed between the cancel and the end of the turn": time.Hour + time.Second,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					turn.Use("Bash", "make deploy", nil)
					turn.Use("WebFetch", "the other page", nil)
					cancelled := turn.Hold()
					time.Sleep(5 * time.Second)
					return cancelled
				})
				r.launch()
				gate := r.daemon.orders()
				r.turn("m1", "Do it.").next()
				pass(closes)
				wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true, TurnOpen: true})
				pass(3 * time.Hour)
				wantReads(t, r.prompts(), "Do it.")
				wantReasons(t, r, launcherwire.EndReasonInterrupted)
				wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{Closed: true, ResultWaiting: true, WorkOwed: true, InputSinceClose: true})
				openAdmission(t, r)
				pass(3 * time.Hour)
				wantReads(t, r.prompts(), "Do it.", words+workOn)
				wantReads(t, r.agent.Shown(r.opened), "Do it.", words+workOn)
				wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted)
				wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{})
			})
		})
	}
}

func diesAtTheCancel(t *testing.T) *rig {
	t.Helper()
	r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
		if turn.Text() != "Do it." {
			return showsItsPromptFirst(turn)
		}
		turn.Show()
		turn.Use("Bash", "make deploy", nil)
		turn.Use("WebFetch", "the other page", nil)
		turn.Hold()
		time.Sleep(time.Minute + 10*time.Second)
		return agentruntest.Outcome{}
	})
	r.agent.Steering, r.agent.Unshown = true, true
	r.launch()
	r.turn("m1", "Do it.").next()
	pass(time.Hour + time.Second)
	if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
		t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
	}
	return r
}

func TestTheAgentReadsWhichCallWasCancelledWhenATurnOfTheProgramCameFirst(t *testing.T) {
	t.Parallel()
	starts, waits := []string{"Do it.", words + again, question}, []string{"Do it.", question, words}
	tooLong := agentruntest.Overloaded()
	tooLong.Terminal = "prompt_too_long"
	for name, tc := range map[string]struct {
		ends  agentruntest.Outcome
		saves bool
		stop  bool
		reads []string
	}{
		"it completed":             {reads: starts},
		"it saved a report":        {saves: true, reads: starts},
		"it failed":                {ends: agentruntest.Overloaded(), reads: starts},
		"the model refused it":     {ends: agentruntest.Outcome{Stop: acp.StopReasonRefusal}, reads: waits},
		"the context was too long": {ends: tooLong, reads: waits},
		"a person stopped it":      {stop: true, reads: waits},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := diesAtTheCancel(t)
				r.wrap = func(program agentrun.Program) agentrun.Program {
					return worksAtOnce{program, func() {
						r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
							if tc.saves {
								r.save(report())
							}
							if tc.stop {
								return turn.Hold()
							}
							return tc.ends
						})
					}}
				}
				r.launch()
				pass(time.Second)
				if tc.stop {
					wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
				}
				pass(30 * time.Minute)
				r.turn("m2", question).next()
				pass(30 * time.Minute)
				wantReads(t, r.agent.Shown(r.opened), tc.reads...)
				if got, want := len(r.prompts()), len(slices.DeleteFunc(slices.Clone(tc.reads), func(text string) bool { return text == words })); got != want {
					t.Errorf("the program got %d prompts, want %d: %q", got, want, r.prompts())
				}
			})
		})
	}
}

func TestOneNewTurnNamesTwoCancelledCalls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := diesAtTheCancel(t)
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return worksAtOnce{program, func() {
				r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Use("WebFetch", "a page", nil)
					return turn.Hold()
				})
			}}
		}
		r.launch()
		pass(3 * time.Hour)
		wantReads(t, r.agent.Shown(r.opened), "Do it.", words+again, "the tool call `a page` (WebFetch)")
		wantPrompts(t, r, "Do it.", wasCancelled)
	})
}

func TestACallThatBeginsLateInATurnHasItsLimitWhenTheModelHasNone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, begins(func(turn *agentruntest.Turn) {
			time.Sleep(time.Minute)
			call = turn.Use("Bash", "make", nil)
		}))
		r.settings.Limits = agentrun.CallLimits{Tool: time.Hour}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour + 59*time.Second)
		r.wantNoCancel("a second before the limit of the call")
		pass(2 * time.Second)
		r.wantCancelFor(call, "Bash")
	})
}

func TestACallThatEndedStaysEndedWhenItsJobReportsProgress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		call := ""
		r := limited(t, begins(func(turn *agentruntest.Turn) {
			call = turn.Use("Bash", "a job", nil)
			turn.Close(call)
		}))
		r.launch()
		r.turn("m1", "Do it.").next()
		for range 5 {
			pass(20 * time.Minute)
			r.agent.Send(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": call, "status": "in_progress"})
		}
		pass(20*time.Minute - time.Second)
		r.wantNoCancel("a second before the limit of the model call after it")
		pass(2 * time.Second)
		r.wantCancelFor(journal.ModelCall, journal.ModelCall)
	})
}

func TestACallUnderTheIDOfAnEarlierOneHasItsOwnLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := limited(t, begins(func(*agentruntest.Turn) {}))
		r.launch()
		r.turn("m1", "Do it.").next()
		begin := func(tool string) {
			r.agent.Send(map[string]any{
				"sessionUpdate": "tool_call", "toolCallId": "call_0", "status": "pending", "kind": "other", "title": tool,
				"_meta": map[string]any{"claudeCode": map[string]any{"toolName": tool}},
			})
		}
		begin("Agent")
		pass(50 * time.Minute)
		r.agent.Send(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call_0", "status": "completed"})
		begin("Bash")
		pass(time.Hour - time.Second)
		r.wantNoCancel("a second before the limit of the second call")
		pass(2 * time.Second)
		r.wantCancelFor("call_0", "Bash")
	})
}

func TestACallFromBeforeTheConversationWasOpenHasItsLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				turn.Call("an old command")
			}
			return agentruntest.Outcome{}
		})
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Second)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.daemon.set(func(d *daemon) { d.got = nil })
		call := ""
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return worksAtOnce{program, func() {
				r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
					call = turn.Use("Agent", "a child", nil)
					return turn.Hold()
				})
			}}
		}
		r.launch()
		pass(4*time.Hour - time.Second)
		r.wantNoCancel("a second before the limit of a wait")
		pass(2 * time.Second)
		r.wantCancelFor(call, "Agent")
		wantPrompts(t, r, "Do it.", "the tool call `a child` (Agent)")
	})
}

func TestACancelledCallIsSaidInItsOwnConversation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := diesAtTheCancel(t)
		first := r.opened
		r.opened = ""
		play := r.agent.Play
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == question {
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m2", question).next()
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		r.turn("m3", "And on.").next()
		pass(time.Hour)
		if r.opened == first {
			t.Fatal("the second agent has the conversation of the first one")
		}
		wantReads(t, r.agent.Shown(r.opened), question, "And on.")
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.agent.Play, r.opened = play, first
		r.launch()
		pass(time.Hour)
		wantReads(t, r.agent.Shown(first), "Do it.", words+again)
	})
}

func TestTheNewTurnAfterACancelComesFirstAndIsTheLaunchers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.settings.Limits = agentrun.CallLimits{Tool: time.Hour}
		r.agent.Play = begins(func(turn *agentruntest.Turn) { turn.Use("Bash", "make", nil) })
		r.launch()
		r.turn("m1", "Do it.").next()
		turn := r.running()
		r.jobEnds("job:call_1", result)
		pass(time.Hour + time.Minute)
		wantPrompts(t, r, "Do it.", wasCancelled, result)
		r.dies()
		wantWriter(t, r, "cancelled-call/"+turn, legionacp.ActorLegion)
	})
}

func TestAStopCountsMoreThanTheCancelOfACall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		overdue bool
		down    bool
	}{
		{name: "before the call limit"},
		{name: "after the limit online", overdue: true},
		{name: "after the limit during a daemon outage", overdue: true, down: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				free := make(chan struct{})
				release := sync.OnceFunc(func() { close(free) })
				defer release()
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					turn.Use("Bash", "make", nil)
					outcome := turn.Hold()
					<-free
					return outcome
				})
				r.settings.Agent = agentrun.Agent{Role: "controller"}
				r.settings.RoleType = "controller"
				r.launch()
				var live *viewer
				if tc.down {
					live = r.view("write")
				}
				r.turn("m1", "Do it.").next()
				turn := r.running()
				conversation := r.opened
				r.daemon.set(func(d *daemon) { d.down = tc.down })
				pass(time.Hour - time.Second)
				if tc.overdue {
					pass(2 * time.Second)
				}
				var stopped *stream[launcherwire.StopAnswer]
				if live != nil {
					live.stop(turn)
				} else {
					stopped = r.stopTurn(turn)
				}
				synctest.Wait()
				kept, err := r.readJournal()
				if err != nil {
					t.Fatal(err)
				}
				open, _ := kept.OpenTurn()
				if err := kept.Close(); err != nil {
					t.Fatal(err)
				}
				if open.ID != turn || !open.Stopped {
					t.Fatalf("the launcher journal holds %+v, want the person's stop of %s before the turn can end", open, turn)
				}
				release()
				if stopped != nil {
					wantStop(t, stopped.next(), launcherwire.StopOutcomeStopped)
				}
				pass(time.Hour)
				wantReads(t, r.agent.Shown(conversation), "Do it.")
				if live != nil {
					live.mu.Lock()
					lines := slices.Clone(live.lines)
					live.mu.Unlock()
					if !slices.Contains(lines, "ends "+turn+" with cancelled") {
						t.Fatalf("the live view received %q, want it told that %s was cancelled", lines, turn)
					}
				}
				r.daemon.set(func(d *daemon) { d.down = false })
				pass(4 * time.Minute)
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
		r := limited(t, begins(nil))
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
		r := limited(t, begins(nil))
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
		r := limited(t, begins(func(turn *agentruntest.Turn) { call = turn.Use("Agent", "a child", nil) }))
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
		r := limited(t, begins(func(turn *agentruntest.Turn) { call = turn.Use("exec_command", "make", nil) }))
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

func TestAJobThatTheCancelEndedIsSaidBeforeTheNextPrompt(t *testing.T) {
	t.Parallel()
	const one = agentrun.StoppedNote + "subagent One"
	for name, tc := range map[string]struct {
		inTheTurn, inTheNext, after bool
		fails, answers              bool
		want                        []string
	}{
		"told before the turn ended":              {inTheTurn: true, want: []string{one, "And on."}},
		"told in the new turn":                    {inTheNext: true, want: []string{wasCancelled, one}},
		"told after the new turn":                 {after: true, want: []string{wasCancelled, one}},
		"told after the new turn failed for good": {after: true, fails: true, want: []string{wasCancelled, one}},
		"told after the turn completed":           {after: true, answers: true, want: []string{one}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.settings.Limits, r.settings.NewTries = agentrun.CallLimits{Tool: time.Hour}, 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch {
					case turn.Text() == "Do it.":
						call := turn.Use("Bash", "make", nil)
						r.jobsRun("One")
						outcome := turn.Hold()
						if tc.inTheTurn {
							r.stopEnds("One")
						}
						if tc.answers {
							turn.Answer(call)
							return agentruntest.Outcome{}
						}
						return outcome
					case strings.Contains(turn.Text(), wasCancelled):
						if tc.inTheNext {
							r.stopEnds("One")
						}
						if r.jobsRun("Two"); !tc.fails {
							r.stopEnds("Two")
						}
						time.Sleep(10 * time.Second)
						if tc.fails {
							return agentruntest.Overloaded()
						}
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(time.Hour + time.Minute)
				if tc.after {
					r.stopEnds("One")
				}
				pass(time.Minute)
				r.turn("m2", "And on.").next()
				pass(time.Minute)
				wantPrompts(t, r, append([]string{"Do it."}, tc.want...)...)
				for i, prompt := range r.prompts() {
					if strings.HasPrefix(prompt, one) != (i > 0 && tc.want[i-1] == one) || strings.Contains(prompt, "subagent Two") {
						t.Errorf("prompt %d is %q, want the job that the cancel ended in front of one prompt, and no other job", i+1, prompt)
					}
				}
			})
		})
	}
}

type play func(r *rig, turn *agentruntest.Turn) agentruntest.Outcome

func hungWorker(t *testing.T, plays ...play) *rig {
	t.Helper()
	r := limited(t, nil)
	r.settings.Agent.Role = "implementer"
	r.daemon.receipt = accepted
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if len(plays) == 0 {
			return agentruntest.Outcome{}
		}
		now := plays[0]
		plays = plays[1:]
		return now(r, turn)
	}
	return r
}

func hangsInACall(_ *rig, turn *agentruntest.Turn) agentruntest.Outcome {
	turn.Use("Bash", "make deploy", nil)
	turn.Use("WebFetch", "the other page", nil)
	return turn.Hold()
}

func startsAndHangs(r *rig, turn *agentruntest.Turn) agentruntest.Outcome {
	r.startTask(firstLaunch)
	return hangsInACall(r, turn)
}

func TestAWorkerIsAskedAboutItsTaskAfterTheTurnThatNamesTheCancelledCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := hungWorker(t, startsAndHangs)
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		wantReads(t, r.prompts(), "Do it.", words+workOn, asksReport)
		wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
		wantSilent(t, r, firstLaunch)
		for i, end := range r.daemon.ends() {
			if (end.Overdue != nil) != (i == 0) || (end.Question != "") != (i == 1) || (end.Silent != nil) != (i == 2) {
				t.Errorf("end %d is %+v, want the call in the first one, the question in the second one and the silence in the third one", i+1, end)
			}
		}
		r.says("m2")
		wantReads(t, r.prompts(), "Do it.", words+workOn, asksReport, "Do m2.")
		wantSilent(t, r, firstLaunch, firstLaunch)
	})
}

func TestAWorkerIsNotAskedAgainWhenTheTurnOfTheQuestionWasCancelled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := hungWorker(t, func(r *rig, _ *agentruntest.Turn) agentruntest.Outcome {
			r.startTask(firstLaunch)
			return agentruntest.Outcome{}
		}, hangsInACall)
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		wantReads(t, r.prompts(), "Do it.", asksReport, words+workOn)
		wantReasons(t, r, launcherwire.EndReasonCompleted, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted)
		wantSilent(t, r, firstLaunch)
		if cancelled := r.daemon.ends()[1]; cancelled.Overdue == nil || cancelled.Silent != nil {
			t.Errorf("the turn of the question ended with %+v, want the cancelled call and no word about silence", cancelled)
		}
		r.says("m2")
		wantReads(t, r.prompts(), "Do it.", asksReport, words+workOn, "Do m2.")
		wantSilent(t, r, firstLaunch, firstLaunch)
	})
}

func TestAWorkerIsToldOnceToStartItsTaskAgainWhenTheLauncherDiedBeforeTheTurnThatNamesTheCancelledCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := hungWorker(t, startsAndHangs, func(r *rig, _ *agentruntest.Turn) agentruntest.Outcome {
			r.startTask(firstLaunch)
			r.save(report())
			return agentruntest.Outcome{}
		})
		r.launch()
		r.turn("m1", "Do it.").next()
		closeAdmission(t, r)
		pass(2 * time.Hour)
		wantReads(t, r.prompts(), "Do it.")
		wantReasons(t, r, launcherwire.EndReasonInterrupted)
		r.dies()
		pass(time.Hour)
		wantReads(t, r.prompts(), "Do it.", words+again)
		r.says("m2")
		wantReads(t, r.prompts(), "Do it.", words+again, "Do m2.")
		if told := strings.Count(strings.Join(r.prompts(), "\n"), again); told != 1 {
			t.Errorf("the worker is told %d times to start its task again, want once: %q", told, r.prompts())
		}
		wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
		wantSilent(t, r)
	})
}

func cancelsFirst(t *testing.T, times int, texts ...string) (*rig, *viewer) {
	t.Helper()
	turns := 0
	r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if turns++; turns <= times {
			turn.Use("Bash", "make", map[string]any{"command": "make"})
			return turn.Hold()
		}
		return worksOn(turn, readsIt)
	})
	r.agent.Steering, r.agent.Unshown = true, true
	r.launch()
	v := r.viewAs(ana, "write")
	promptedTurn(r)
	for i, text := range texts {
		v.steer(fmt.Sprintf("m-8%d", i+1), text, legionacp.OutcomeInjected)
		pass(time.Millisecond)
	}
	pass(time.Duration(times)*time.Hour + time.Minute)
	if got := cancels(r); got != times {
		t.Fatalf("the program got %d cancels, want %d", got, times)
	}
	return r, v
}

func TestAMessageOfACancelledTurnGoesIntoTheNextOneWhileItRuns(t *testing.T) {
	t.Parallel()
	for name, texts := range map[string][]string{"one message": {"Use main."}, "two messages": {"Use main.", "Use it now."}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, v := cancelsFirst(t, 1, texts...)
				wantPrompts(t, r, "Do it.", wasCancelled)
				for i, text := range texts {
					r.wantGiven("in the turn after the cancel", text, 2)
					wantShown(t, r, text, 1)
					v.steer(fmt.Sprintf("m-8%d", i+1), text, legionacp.OutcomeInjected)
				}
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", wasCancelled)
				for i, text := range texts {
					r.wantGiven("in all", text, 2)
					v.wantStates(fmt.Sprintf("m-8%d", i+1), "saved", "saved")
				}
			})
		})
	}
}

func TestAMessageOfTwoCancelledTurnsGetsATurnOfItsOwn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, v := cancelsFirst(t, 2, "Use main.")
		wantPrompts(t, r, "Do it.", wasCancelled, wasCancelled)
		r.wantGiven("in the turn after two cancels", "Use main.", 2)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", wasCancelled, wasCancelled, "Use main.")
		r.wantGiven("in all", "Use main.", 3)
		wantShown(t, r, "Use main.", 1)
		v.wantStates("m-81", "saved")
	})
}

func TestAMessageWithWhichTheProgramHangsEachTimeComesToAnEnd(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		shows bool
		hangs int
	}{
		"its own turn shows it":           {true, 3},
		"the conversation never shows it": {false, 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				hangs := func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Use("Bash", "make", nil)
					turn.Hold()
					time.Sleep(time.Minute)
					return agentruntest.Outcome{}
				}
				r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
					own := turn.Text() == "Use main."
					if !own || tc.shows {
						turn.Show()
					}
					if own {
						return hangs(turn)
					}
					select {
					case <-turn.Steers():
						return hangs(turn)
					case <-time.After(longWork):
						return agentruntest.Outcome{}
					}
				})
				r.agent.Steering, r.agent.Unshown, r.agent.Keeps, r.wrap = true, true, true, keepsAll
				r.launch()
				promptedTurn(r)
				r.viewAs(ana, "write").steer("m-81", "Use main.", legionacp.OutcomeInjected)
				for range tc.hangs {
					pass(time.Hour + time.Second)
					if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
						t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
					}
					r.launch()
				}
				v := r.viewAs(ana, "write")
				pass(3 * time.Hour)
				if tc.shows {
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					wantShown(t, r, "Use main.", 1)
				} else {
					v.wantStates("m-81", "refused")
				}
				r.wantGiven("in all", "Use main.", tc.hangs)
				if got := r.prompted("Use main."); got != tc.hangs-2 {
					t.Fatalf("the message got %d turns of its own, want %d; the prompts were %q", got, tc.hangs-2, r.prompts())
				}
			})
		})
	}
}

func TestAMessageOfAFailedTurnGoesIntoTheNewTryWhileItRuns(t *testing.T) {
	t.Parallel()
	for name, texts := range map[string][]string{"one message": {"Use main."}, "two messages": {"Use main.", "Use it now."}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						for range texts {
							<-turn.Steers()
						}
						return agentruntest.Overloaded()
					}
					return worksOn(turn, readsIt)
				}
				v := r.viewAs(ana, "write")
				promptedTurn(r)
				for i, text := range texts {
					v.steer(fmt.Sprintf("m-8%d", i+1), text, legionacp.OutcomeInjected)
					pass(time.Millisecond)
				}
				passUntil(t, time.Second, func() bool { return len(r.prompts()) == 2 })
				pass(time.Minute)
				for _, text := range texts {
					r.wantGiven("in the new try", text, 2)
					wantShown(t, r, text, 1)
				}
				pass(time.Hour)
				if prompts := r.prompts(); len(prompts) != 2 {
					t.Fatalf("the program got the prompts %q, want the turn that failed and its new try", prompts)
				}
				for i := range texts {
					v.wantStates(fmt.Sprintf("m-8%d", i+1), "saved")
				}
			})
		})
	}
}

func TestTheWorkEndsWithoutAMessageThatMakesEachTurnFail(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Use main." {
				return agentruntest.Overloaded()
			}
			select {
			case <-turn.Steers():
				return agentruntest.Overloaded()
			case <-time.After(longWork):
				return agentruntest.Outcome{}
			}
		}
		v := r.viewAs(ana, "write")
		promptedTurn(r)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(3 * time.Hour)
		failed, completed := launcherwire.EndReasonFailed, launcherwire.EndReasonCompleted
		wantReasons(t, r, failed, failed, completed, failed, completed)
		wantPrompts(t, r, "Do it.", newTry, newTry, "Use main.", newTry)
		r.wantGiven("in all", "Use main.", 3)
		wantShown(t, r, "Use main.", 1)
	})
}

func TestFailedTurnsOfItsOwnDoNotRefuseAMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := onTheWay(t, keepsAll, func(*agentruntest.Turn, string) {}, "Use main.")
		play, own := r.agent.Play, 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Use main." {
				if own++; own <= 3 {
					return agentruntest.Overloaded().WithoutRow()
				}
			}
			return play(turn)
		}
		r.dies()
		pass(time.Minute)
		r.wantGiven("before the second death", "Use main.", 2)
		r.dies()
		v := r.viewAs(ana, "write")
		pass(5 * time.Hour)
		if got := r.prompted("Use main."); got != 4 {
			t.Fatalf("the message got %d turns of its own, want three that failed and one more; the prompts were %q", got, r.prompts())
		}
		wantShown(t, r, "Use main.", 1)
		v.wantStates("m-81", "saved")
	})
}

func TestNoLostMessageGoesIntoATurnThatTheLauncherCancels(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		turns := 0
		r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			switch turns++; turns {
			case 1:
				return turn.Hold()
			case 2:
				turn.Use("Bash", "make", map[string]any{"command": "make"})
				cancelled := turn.Hold()
				time.Sleep(10 * time.Second)
				return cancelled
			default:
				return worksOn(turn, readsIt)
			}
		})
		r.agent.Steering, r.agent.Unshown, r.agent.Keeps, r.wrap = true, true, true, keepsAll
		r.launch()
		promptedTurn(r)
		r.viewAs(ana, "write").steer("m-81", "Use main.", legionacp.OutcomeInjected)
		r.dies()
		pass(100 * time.Millisecond)
		closeAdmission(t, r)
		pass(time.Hour)
		openAdmission(t, r)
		pass(5 * time.Second)
		if cancels(r) == 0 {
			t.Fatal("the program got no cancel")
		}
		r.wantGiven("in the turn that is cancelled", "Use main.", 1)
		pass(time.Minute)
		r.wantGiven("in the next turn", "Use main.", 2)
		wantPrompts(t, r, "Do it.", "was interrupted", wasCancelled)
		wantShown(t, r, "Use main.", 1)
	})
}

func TestAStopOfTheTurnThatTookACancelledMessageDropsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := limited(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				turn.Use("Bash", "make", map[string]any{"command": "make"})
			}
			return turn.Hold()
		})
		r.agent.Steering, r.agent.Unshown = true, true
		r.launch()
		v := r.viewAs(ana, "write")
		promptedTurn(r)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Hour + time.Minute)
		r.wantGiven("in the turn after the cancel", "Use main.", 2)
		v.stop(r.running())
		pass(time.Hour)
		v.wantStates("m-81", "dropped")
		r.wantGiven("in all", "Use main.", 2)
		wantPrompts(t, r, "Do it.", wasCancelled)
	})
}
