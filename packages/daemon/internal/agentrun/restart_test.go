package agentrun_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const again = "run `dispatch start-task` again"

func TestInterruptedTurnGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs == 1 {
				turn.Answer(turn.Call("ls"))
				turn.Call("dispatch start-task")
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.crash()
		r.launch()
		wantPrompts(t, r, "Do it.", "never got an answer")
		prompt := r.prompts()[1]
		if !strings.Contains(prompt, "- `dispatch start-task`") || strings.Contains(prompt, "- `ls`") || !strings.Contains(prompt, again) {
			t.Fatalf("the prompt is %q, want it to name the one call without an answer, and the new launch", prompt)
		}
		pass(time.Hour)
		wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted)
		if _, started := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted); !started {
			t.Fatal("the message of the interrupted turn is not started")
		}
		wantPrompts(t, r, "Do it.", "was interrupted")
	})
}

func TestSecondCrashStillOwesTheTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.crash()
		r.launch()
		r.crash()
		r.launch()
		wantPrompts(t, r, "Do it.", "was interrupted", "was interrupted")
	})
}

func TestInterruptedTurnThatSavedAWaitIsNotOwed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.save(wait())
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.crash()
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		if len(r.daemon.waits) != 1 {
			t.Fatalf("the daemon got the wait %d times, want once", len(r.daemon.waits))
		}
	})
}

func diedWithAnOpenTurn(t *testing.T, r *rig, message string) (turn string) {
	t.Helper()
	kept, err := journal.Open(r.settings.Journal, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	begun, err := kept.BeginTurn(journal.KindWork, message)
	if err != nil {
		t.Fatal(err)
	}
	if err := kept.Close(); err != nil {
		t.Fatal(err)
	}
	return begun.ID
}

func wrotePrompt(t *testing.T, r *rig, text string) {
	t.Helper()
	pass(time.Second)
	defer pass(time.Second)
	row, err := json.Marshal(map[string]any{
		"type": "user", "uuid": "0d5a1f0e-3f0a-4f7e-9c0b-7a4f5b1a2c3d", "origin": map[string]any{"kind": "human"}, "timestamp": time.Now().UTC(),
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(append(row, '\n')); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMessageOfAnOpenTurnIsProvedByItsOwnContent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		wrote string
		sent  bool
	}{
		"nothing after the start of the turn": {},
		"another prompt":                      {wrote: "Something else."},
		"a prompt with more than the message": {wrote: "Do it. But first, ask."},
		"the message itself":                  {wrote: "Do it.", sent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.turn("m0", "Do it.").next()
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				open := diedWithAnOpenTurn(t, r, "m1")
				if tc.wrote != "" {
					wrotePrompt(t, r, tc.wrote)
				}
				r.launch()
				started, ok := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted)
				for try := 0; !ok && try < 5; try++ {
					pass(time.Minute)
					started, ok = r.turn("m1", "Do it.").next().(launcherwire.TurnStarted)
				}
				if !ok {
					t.Fatal("the message m1 never started")
				}
				pass(time.Minute)
				shown := r.agent.Shown(r.opened)
				if times := len(slices.DeleteFunc(slices.Clone(shown), func(text string) bool { return text != "Do it." })); times != 2 {
					t.Fatalf("the message m1 is lost: the runner says that it started, and the conversation holds only %q, want its text once for m0 and once for m1", shown)
				}
				if proved := started.Turn == open; proved != tc.sent {
					t.Fatalf("the turn that was open at the crash counts as the turn of m1: %t, want %t", proved, tc.sent)
				}
				if again := slices.Contains(r.prompts()[1:], "Do it."); again == tc.sent {
					t.Fatalf("the message m1 was sent after the crash: %t, want %t", again, !tc.sent)
				}
			})
		})
	}
}

func TestMessageWithTheSameTextProvesNothingInTheMillisecondOfAnEnd(t *testing.T) {
	t.Parallel()
	for name, older := range map[string]bool{"of the turn before": true, "of its own turn": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				pass(300 * time.Microsecond)
				r.turn("m0", map[bool]string{true: "Run the tests.", false: "Earlier work."}[older]).next()
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				open := diedWithAnOpenTurn(t, r, "m1")
				pass(time.Second)
				r.launch()
				if !older {
					r.turn("m2", "Run the tests.").next()
				}
				sent := len(r.prompts())
				started, ok := r.turn("m1", "Run the tests.").next().(launcherwire.TurnStarted)
				if !ok {
					t.Fatal("the message m1 got no turn")
				}
				pass(time.Second)
				if started.Turn == open || len(r.prompts()) != sent+1 {
					t.Fatal("the message m1 is lost: it was never sent, and another message with the same text counts as its proof, so it gets no turn")
				}
			})
		})
	}
}

func TestMessageOfATurnThatTheJournalForgotIsNotLost(t *testing.T) {
	t.Parallel()
	for name, wrote := range map[string]bool{"and that never sent it": false, "and that sent it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.turn("m0", "Earlier work.").next()
				pass(time.Second)
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				open := diedWithAnOpenTurn(t, r, "m1")
				if wrote {
					wrotePrompt(t, r, "Do it.")
				}
				for range 2 {
					r.launch()
					pass(time.Minute)
					if err := r.end(); err != nil {
						t.Fatal(err)
					}
				}
				kept, err := r.readJournal()
				if err != nil {
					t.Fatal(err)
				}
				if slices.ContainsFunc(kept.Ends(), func(end journal.End) bool { return end.Turn == open }) {
					t.Fatal("the journal still has the end of the turn, so this test shows nothing")
				}
				r.launch()
				sent := len(r.prompts())
				r.turn("m1", "Do it.").next()
				prompts := r.prompts()[sent:]
				if want := map[bool]string{false: "Do it.", true: "`m1`"}[wrote]; len(prompts) != 1 || !strings.Contains(prompts[0], want) {
					t.Fatalf("the message m1 is lost: after the journal dropped the end of its turn, its prompts are %q, want one with %q", prompts, want)
				}
			})
		})
	}
}

func TestMessageInTheConversationComesAsAPointerAfterEachRestart(t *testing.T) {
	t.Parallel()
	for name, crash := range map[string]bool{"after an order": false, "after a crash": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						turn.Until(finish)
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				if answer, busy := r.turn("m2", "And this.").next().(launcherwire.TurnBusy); !busy {
					t.Fatalf("got the answer %+v, want busy", answer)
				}
				pass(time.Second)
				r.agent.Put(r.opened, "And this.")
				if crash {
					r.crash()
				} else {
					close(finish)
					pass(time.Second)
					if err := r.end(); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 {
					r.launch()
					pass(time.Minute)
					if err := r.end(); err != nil {
						t.Fatal(err)
					}
				}
				r.launch()
				pass(time.Minute)
				r.turn("m2", "And this.").next()
				prompts := r.prompts()
				if last := prompts[len(prompts)-1]; !strings.Contains(last, "`m2`") || strings.Contains(last, "And this.") {
					t.Fatalf("the message m2 is in the conversation already, and the agent gets its work twice: %q", prompts)
				}
			})
		})
	}
}

func TestOldMessageWithTheSameTextIsNotTheOneThatWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				turn.Until(finish)
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m0", "Run the tests.").next()
		pass(time.Second)
		r.turn("m1", "Do it.").next()
		if answer, busy := r.turn("m2", "Run the tests.").next().(launcherwire.TurnBusy); !busy {
			t.Fatalf("got the answer %+v, want busy", answer)
		}
		close(finish)
		pass(time.Second)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		r.turn("m2", "Run the tests.").next()
		if prompts := r.prompts(); prompts[len(prompts)-1] != "Run the tests." {
			t.Fatalf("the message m2 is lost: its prompt sends the agent back to an older message with the same text, which had its turn: %q", prompts)
		}
	})
}

func TestStoppedTurnIsNotOwed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.Hold()
			time.Sleep(time.Hour)
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeNotKnown)
		r.crash()
		wantReasons(t, r, launcherwire.EndReasonStopped)
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
	})
}

func TestEachStartForgetsTheLaunch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.answer = agentrun.StartAnswer{Launch: firstLaunch}
		if _, may := r.startTask().(launcherwire.MayStart); !may {
			t.Fatal("the agent may not start")
		}
		if identity := r.identity(); identity.Attempt != "a1" || identity.TaskIssue != "LEG-7" || identity.Launch != 1 || identity.BindingID != "b1" {
			t.Fatalf("got the identity %+v, want it with the launch", identity)
		}
		r.turn("m1", "Do it.").next()
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		if identity := r.identity(); identity.Attempt != "" {
			t.Fatalf("got the identity %+v, want it without the launch of the earlier start", identity)
		}
	})
}

func TestNewTryAfterARestartAsksForTheTaskAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs == 1 {
				return agentruntest.Overloaded()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", again)
	})
}

func TestCallThatTheConversationLacksIsNamedAfterTheProgramDied(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ own, dies bool }{
		"at once":                     {},
		"after a turn of the program": {own: true},
		"and when the launcher dies while the agent is told": {dies: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				runs := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch runs++; runs {
					case 1:
						turn.Answer(turn.Call("ls"))
						turn.Announce("send the report")
						return turn.Hold()
					case 2, 4:
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				synctest.Wait()
				r.crash()
				if tc.own {
					finish := make(chan struct{})
					r.wrap = func(program agentrun.Program) agentrun.Program {
						return worksAtOnce{program, func() {
							r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
								turn.Until(finish)
								return agentruntest.Outcome{}
							})
						}}
					}
					r.launch()
					r.wrap = nil
					pass(time.Second)
					wantPrompts(t, r, "Do it.")
					close(finish)
				} else {
					r.launch()
				}
				pass(time.Second)
				if tc.dies {
					r.dies()
				} else {
					r.crash()
					r.launch()
				}
				pass(time.Hour)
				r.turn("m2", "Next.").next()
				synctest.Wait()
				r.crash()
				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "never got an answer", "never got an answer", "Next.", "was interrupted")
				prompts := r.prompts()
				for i, prompt := range prompts[1:3] {
					if !strings.Contains(prompt, "- `send the report`") || strings.Contains(prompt, "- `ls`") || !strings.Contains(prompt, "can be missing") {
						t.Fatalf("prompt %d is %q, want it to name the call that the program reported and the conversation lacks", i+2, prompt)
					}
				}
				if last := prompts[4]; strings.Contains(last, "send the report") || !strings.Contains(last, "can be missing") {
					t.Fatalf("the prompt after a later kill is %q, want it without the call that the agent was told of in a turn that ended", last)
				}
			})
		})
	}
}

func TestPromptAfterTheLauncherDiedSaysThatACallCanBeMissing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs == 1 {
				turn.Answer(turn.Call("ls"))
				turn.Announce("send the report")
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		synctest.Wait()
		r.dies()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "was interrupted")
		if prompt := r.prompts()[1]; !strings.Contains(prompt, "This conversation shows no tool call of that turn without an answer.") || !strings.Contains(prompt, "can be missing") {
			t.Fatalf("the prompt after the launcher died is %q, want it to say that a call from right before the end can be missing", prompt)
		}
	})
}
