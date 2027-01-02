package agentrun_test

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const again = "run `dispatch task start` again"

func TestInterruptedTurnGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs == 1 {
				turn.Answer(turn.Call("ls"))
				turn.Call("dispatch task start")
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.crash()
		r.launch()
		wantPrompts(t, r, "Do it.", "The saved records show no answer for these tool calls")
		prompt := r.prompts()[1]
		if !strings.Contains(prompt, "- `dispatch task start`") || strings.Contains(prompt, "- `ls`") || !strings.Contains(prompt, again) {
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

func TestInterruptedTurnThatSavedAReportOrWaitIsNotOwed(t *testing.T) {
	t.Parallel()
	for name, save := range map[string]func() launcherwire.SavedRequest{
		"report": func() launcherwire.SavedRequest { return report() },
		"wait":   func() launcherwire.SavedRequest { return waitFor(12 * time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.keepsLogin = true
				var key string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					key = r.save(save())
					return turn.Hold()
				}
				r.launch()
				r.startTask(firstLaunch)
				started := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted)
				r.crash()

				data, err := os.ReadFile(r.savedPath(key))
				if err != nil {
					t.Fatal(err)
				}
				saved, err := launcherwire.DecodeSavedRequest(data)
				if err != nil {
					t.Fatal(err)
				}
				var launch journal.Launch
				switch request := saved.(type) {
				case launcherwire.SavedReport:
					launch = journal.Launch{Issue: request.Issue, Attempt: request.Attempt, Number: request.Launch, BindingID: request.BindingID}
				case launcherwire.SavedWait:
					launch = journal.Launch{Issue: request.Issue, Attempt: request.Attempt, Number: request.Launch, BindingID: request.BindingID}
				}
				if want := (journal.Launch{Issue: firstLaunch.Issue, Attempt: firstLaunch.Attempt, Number: firstLaunch.Number, BindingID: firstLaunch.BindingID}); launch != want {
					t.Fatalf("saved request %s names launch %+v, want %+v", key, launch, want)
				}

				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
				ends := r.daemon.ends()
				if len(ends) != 1 || ends[0].Turn != started.Turn || ends[0].Reason != launcherwire.EndReasonInterrupted ||
					!slices.Equal(ends[0].Saved, []string{key}) {
					t.Fatalf("daemon got %+v, want the interrupted turn %s with saved request %s once", ends, started.Turn, key)
				}
				if wait, isWait := saved.(launcherwire.SavedWait); isWait {
					if !slices.Equal(r.daemon.waits, []launcherwire.SavedWait{wait}) {
						t.Fatalf("Dispatch got waits %+v, want the saved wait %+v once", r.daemon.waits, wait)
					}
				} else if got := r.daemon.sent(); got != 1 {
					t.Fatalf("Dispatch got %d reports, want the saved report once", got)
				}
			})
		})
	}
}

func diedWithAnOpenTurn(t *testing.T, r *rig, message string) (turn string) {
	t.Helper()
	kept, err := journal.Open(r.settings.Journal, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	begun, err := kept.BeginTurn(journal.KindWork, message, "", 0, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := kept.Close(); err != nil {
		t.Fatal(err)
	}
	return begun.ID
}

func wrotePrompt(t *testing.T, r *rig, turn, text string) {
	t.Helper()
	pass(time.Second)
	defer pass(time.Second)
	row, err := json.Marshal(map[string]any{
		"type": "user", "uuid": turn, "origin": map[string]any{"kind": "human"}, "timestamp": time.Now().UTC(),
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
					wrotePrompt(t, r, open, "Do it.")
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
				if err := kept.Confirm(open); !errors.Is(err, journal.ErrUnknownTurn) {
					t.Fatal("the journal still has the end of the turn, so this test shows nothing")
				}
				r.launch()
				sent := len(r.prompts())
				answer := r.turn("m1", "Do it.").next()
				prompts := r.prompts()[sent:]
				if started, ok := answer.(launcherwire.TurnStarted); wrote && (!ok || started.Turn != open || len(prompts) != 0) {
					t.Fatalf("the conversation shows the prompt of the turn %s for m1, and m1 got the answer %+v and the prompts %q, want that this turn started", open, answer, prompts)
				}
				if !wrote && (len(prompts) != 1 || prompts[0] != "Do it.") {
					t.Fatalf("the message m1 is lost: after the journal dropped the end of its turn, its prompts are %q, want one with its text", prompts)
				}
			})
		})
	}
}

func diedInTheTurnOfM1(t *testing.T, finish <-chan struct{}) (r *rig, turn string) {
	t.Helper()
	r = newRig(t)
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if turn.Text() != "Earlier work." {
			turn.Until(finish)
		}
		return agentruntest.Outcome{}
	}
	r.launch()
	r.turn("m0", "Earlier work.").next()
	pass(time.Second)
	if err := r.end(); err != nil {
		t.Fatal(err)
	}
	return r, diedWithAnOpenTurn(t, r, "m1")
}

func wantOnce(t *testing.T, r *rig, text string) {
	t.Helper()
	shown := r.agent.Shown(r.opened)
	if times := len(slices.DeleteFunc(slices.Clone(shown), func(other string) bool { return other != text })); times != 1 {
		t.Fatalf("the conversation holds %q %d times, want once: %q", text, times, shown)
	}
}

func TestPromptOfADeadLauncherIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	for name, leaves := range map[string]func(*testing.T, *rig, string){
		"and the next launcher died too": func(t *testing.T, r *rig, turn string) {
			wrotePrompt(t, r, turn, "Do it.")
			r.launch()
			r.crash()
		},
		"and the prompt came after the recorded end": func(t *testing.T, r *rig, turn string) {
			kept, err := journal.Open(r.settings.Journal, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			_, err = kept.EndTurn(turn, journal.Ending{Reason: launcherwire.EndReasonInterrupted}, nil)
			if err := errors.Join(err, kept.Close()); err != nil {
				t.Fatal(err)
			}
			wrotePrompt(t, r, turn, "Do it.")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				finish := make(chan struct{})
				r, turn := diedInTheTurnOfM1(t, finish)
				leaves(t, r, turn)
				r.launch()
				sent := len(r.prompts())
				if other := r.running(); other == "" || other == turn {
					t.Fatalf("the turn %q runs, want another one than %q, so this test shows nothing", other, turn)
				}
				answer := r.turn("m1", "Do it.").next()
				if started, ok := answer.(launcherwire.TurnStarted); !ok || started.Turn != turn {
					t.Fatalf("the conversation shows the prompt of the turn %s for m1, and m1 got the answer %+v: after busy, the plugin writes the text a second time", turn, answer)
				}
				close(finish)
				pass(time.Minute)
				if prompts := r.prompts()[sent:]; len(prompts) != 0 {
					t.Fatalf("m1 had its turn, and after it the program got the prompts %q", prompts)
				}
				wantOnce(t, r, "Do it.")
			})
		})
	}
}

func TestMessageThatNeverCameToTheProgramGoesIntoTheRunningTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		finish := make(chan struct{})
		r, _ := diedInTheTurnOfM1(t, finish)
		r.launch()
		sent := len(r.prompts())
		answer := r.turn("m1", "Do it.").within(time.Second)
		if busy, ok := answer.(launcherwire.TurnBusy); !ok || r.running() == "" || busy.Turn != r.running() {
			t.Fatalf("nobody wrote m1 into the conversation, the turn %q runs, and m1 got the answer %+v, want busy, so that the agent reads it in that turn", r.running(), answer)
		}
		r.agent.Put(r.opened, "Do it.")
		close(finish)
		pass(time.Second)
		if answer, started := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted); !started {
			t.Fatalf("m1 got the answer %+v after the turn, want that it started", answer)
		}
		pass(time.Minute)
		if prompts := r.prompts()[sent:]; len(prompts) != 1 || !strings.Contains(prompts[0], "`m1`") || strings.Contains(prompts[0], "Do it.") {
			t.Fatalf("the plugin wrote m1 into the conversation, and the program got the prompts %q for it, want one that points to it and does not write it again", prompts)
		}
	})
}

func TestMessageIsLookedForAgainWhenTheNextTurnStarts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		finish := make(chan struct{})
		r, turn := diedInTheTurnOfM1(t, finish)
		var back func()
		r.daemon.onChange = func(agentrun.State) {
			if back == nil {
				back = r.journalAway()
			}
		}
		r.worksFirst(finish)
		r.launch()
		pass(time.Second)
		if back == nil || r.running() != "" {
			t.Fatalf("the journal is away: %t, and the turn %q runs, so this test shows nothing", back != nil, r.running())
		}
		sent := len(r.prompts())
		message := r.turn("m1", "Do it.")
		message.silent()
		wrotePrompt(t, r, turn, "Do it.")
		message.silent()
		if other := r.running(); other != "" {
			t.Fatalf("the turn %s has started, so this test shows nothing about the time before it", other)
		}
		back()
		answer := message.within(launcherwire.RepeatAfter)
		if started, ok := answer.(launcherwire.TurnStarted); !ok || started.Turn != turn {
			t.Fatalf("the prompt of the turn %s for m1 came into the conversation before the next turn started, and m1 got the answer %+v: after busy, the plugin writes the text a second time", turn, answer)
		}
		close(finish)
		pass(time.Minute)
		if prompts := r.prompts()[sent:]; len(prompts) != 1 || !strings.Contains(prompts[0], "was interrupted") {
			t.Fatalf("m1 had its turn, and the program got the prompts %q, want only the one that goes on with the interrupted work", prompts)
		}
		wantOnce(t, r, "Do it.")
	})
}

func TestPromptThatTheProgramTookAndNeverShowedIsNotLost(t *testing.T) {
	t.Parallel()
	for name, during := range map[string]bool{"when the message comes during the next turn": true, "when it comes after that turn": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish := make(chan struct{})
				runs := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					switch runs++; runs {
					case 1:
						return turn.Reply("OK")
					case 2:
						return turn.Hold()
					}
					turn.Show()
					turn.Until(finish)
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m0", "Earlier work.").next()
				pass(time.Second)
				r.turn("m1", "Do it.").silent()
				pass(time.Second)
				if shown := r.agent.Shown(r.opened); !slices.Contains(r.prompts(), "Do it.") || slices.Contains(shown, "Do it.") {
					t.Fatalf("the program got the prompts %q, and the conversation shows %q, so this test shows nothing", r.prompts(), shown)
				}
				r.crash()
				r.launch()
				if !during {
					close(finish)
					pass(time.Second)
				}
				answer := r.turn("m1", "Do it.").next()
				if _, busy := answer.(launcherwire.TurnBusy); busy != during {
					t.Fatalf("m1 got the answer %+v, want busy: %t", answer, during)
				}
				if during {
					close(finish)
					pass(time.Second)
					answer = r.turn("m1", "Do it.").next()
				}
				if _, started := answer.(launcherwire.TurnStarted); !started {
					t.Fatalf("the program took m1 and died before it wrote it, and m1 got the answer %+v, want a turn", answer)
				}
				pass(time.Minute)
				wantPrompts(t, r, "Earlier work.", "Do it.", "was interrupted", "Do it.")
				wantOnce(t, r, "Do it.")
			})
		})
	}
}

func tookM1(t *testing.T, r *rig, outcome agentruntest.Outcome) (show func(), m1 *stream[launcherwire.TurnAnswer]) {
	t.Helper()
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		if show != nil || turn.Text() != "Do it." {
			return turn.Reply("OK")
		}
		show = turn.Show
		return outcome.WithoutRow()
	}
	r.launch()
	m1 = r.turn("m1", "Do it.")
	if ends, shown := r.daemon.ends(), r.agent.Shown(r.opened); show == nil || len(ends) != 1 || len(shown) != 0 {
		t.Fatalf("the program took the prompt: %t, the daemon got the ends %+v, and the conversation shows %q, so this test shows nothing", show != nil, ends, shown)
	}
	return show, m1
}

func TestPromptThatLandsAfterItsTurnIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tries int
		late  time.Duration
		want  []string
	}{
		"while a request waits":       {late: 300 * time.Millisecond, want: []string{"Do it."}},
		"before the new try":          {tries: 3, late: 300 * time.Millisecond, want: []string{"Do it.", "API Error: 529 Overloaded"}},
		"after the new try has begun": {tries: 3, late: 15 * time.Second, want: []string{"Do it.", "API Error: 529 Overloaded"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.settings.NewTries = tc.tries
				show, m1 := tookM1(t, r, agentruntest.Overloaded())
				turn := r.daemon.ends()[0].Turn
				var repeat *stream[launcherwire.TurnAnswer]
				if tc.tries == 0 {
					repeat = r.turn("m1", "Do it.")
				}
				pass(tc.late)
				show()
				pass(time.Minute)
				wantOnce(t, r, "Do it.")
				wantPrompts(t, r, tc.want...)
				if repeat != nil {
					wantStarted(t, repeat.next(), turn)
				}
				wantStarted(t, m1.next(), turn)
			})
		})
	}
}

func TestPromptThatTheProgramTookIsWrittenAgainOnlyAfterItsEnd(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(path string, before, whole []byte) error{
		"when its row never came": func(path string, before, _ []byte) error { return os.WriteFile(path, before, 0o600) },
		"when its row is cut off": func(path string, _, whole []byte) error { return os.WriteFile(path, whole[:len(whole)-20], 0o600) },
		"when other rows follow its cut row": func(path string, _, whole []byte) error {
			return os.WriteFile(path, append(slices.Clone(whole[:len(whole)-20]), "\n{\"type\":\"mode\"}\n"...), 0o600)
		},
		"when the conversation has no file": func(path string, _, _ []byte) error { return os.Remove(path) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var log logged
				r.settings.Log = slog.New(slog.NewTextHandler(&log, nil))
				show, m1 := tookM1(t, r, agentruntest.Outcome{})
				turn := r.daemon.ends()[0].Turn
				path := filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl")
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				show()
				whole, err := os.ReadFile(path)
				if err := errors.Join(err, spoil(path, before, whole)); err != nil {
					t.Fatal(err)
				}
				if answer := m1.within(launcherwire.RepeatAfter + time.Second); answer != nil {
					t.Fatalf("the program holds m1 in its memory, the conversation does not show it, and m1 got the answer %+v", answer)
				}
				for range 5 {
					if answer := r.turn("m1", "Do it.").within(launcherwire.RepeatAfter + time.Second); answer != nil {
						t.Fatalf("the program holds m1 in its memory, the conversation does not show it, and a repeat of m1 got the answer %+v", answer)
					}
				}
				wantPrompts(t, r, "Do it.")
				lines := slices.DeleteFunc(strings.Split(log.String(), "\n"), func(line string) bool { return !strings.Contains(line, "level=ERROR") })
				if len(lines) != 1 || !strings.Contains(lines[0], "turn="+turn) || !strings.Contains(lines[0], "message=m1") ||
					!strings.Contains(lines[0], "conversation="+r.opened) || strings.Contains(lines[0], "Do it.") {
					t.Fatalf("m1 waits, and the log has the errors %q, want one with the turn %s, the message and the conversation, and without the text", lines, turn)
				}

				r.crash()
				if _, err := os.Stat(path); err != nil {
					r.opened = ""
				}
				r.launch()
				answer := r.turn("m1", "Do it.").next()
				if started, ok := answer.(launcherwire.TurnStarted); !ok || started.Turn == turn {
					t.Fatalf("the program that held m1 is gone, and m1 got the answer %+v, want a new turn", answer)
				}
				pass(time.Minute)
				wantPrompts(t, r, "Do it.", "Do it.")
				wantOnce(t, r, "Do it.")
			})
		})
	}
}

func TestRowThatIsStillBeingWrittenIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var log logged
		r.settings.Log = slog.New(slog.NewTextHandler(&log, nil))
		show, m1 := tookM1(t, r, agentruntest.Outcome{})
		path := filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl")
		show()
		whole, err := os.ReadFile(path)
		if err := errors.Join(err, os.WriteFile(path, whole[:len(whole)-20], 0o600)); err != nil {
			t.Fatal(err)
		}
		pass(300 * time.Millisecond)
		repeat := r.turn("m1", "Do it.")
		repeat.silent()
		if err := os.WriteFile(path, whole, 0o600); err != nil {
			t.Fatal(err)
		}
		pass(time.Minute)
		wantPrompts(t, r, "Do it.")
		wantStarted(t, repeat.next(), r.daemon.ends()[0].Turn)
		wantStarted(t, m1.next(), r.daemon.ends()[0].Turn)
		if strings.Contains(log.String(), "level=ERROR") {
			t.Fatalf("the row came before the runner had looked often, and the log has an error:\n%s", log.String())
		}
	})
}

func TestStoppedMessageThatTheProgramTookIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				return turn.Hold().WithoutRow()
			}
			turn.Show()
			turn.Until(finish)
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").silent()
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		wantRefused(t, r.turn("m1", "Do it.").within(time.Second), launcherwire.RefusalStopped)
		r.turn("m2", "Something else.").next()
		if answer := r.turn("m1", "Do it.").within(launcherwire.RepeatAfter + time.Second); answer != nil {
			t.Fatalf("the program holds m1 in its memory, the next turn has ended the stop, and m1 got the answer %+v", answer)
		}
		close(finish)
		pass(time.Second)
		if answer := r.turn("m1", "Do it.").within(launcherwire.RepeatAfter + time.Second); answer != nil {
			t.Fatalf("the program holds m1 in its memory, no turn runs, and m1 got the answer %+v", answer)
		}
		wantPrompts(t, r, "Do it.", "Something else.")
	})
}

func TestNewMessageDoesNotWaitForAPromptThatIsNotShown(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]bool{"of the running turn": false, "of the turn before": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish, work := make(chan struct{}), make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Until(finish)
					return agentruntest.Outcome{}.WithoutRow()
				}
				r.launch()
				r.turn("m1", "Do it.").silent()
				first := r.running()
				if over {
					close(finish)
					go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Until(work)
						return agentruntest.Outcome{}
					})
					synctest.Wait()
				}
				if running, shown := r.running(), r.agent.Shown(r.opened); running == "" || (running != first) != over || len(shown) != 0 {
					t.Fatalf("the turn %q runs after the turn %q, and the conversation shows %q, so this test shows nothing", running, first, shown)
				}
				answer := r.turn("m2", "And this.").within(time.Second)
				if busy, ok := answer.(launcherwire.TurnBusy); !ok || busy.Turn != r.running() {
					t.Fatalf("the new message m2 got the answer %+v, want busy at once with the turn %s", answer, r.running())
				}
				close(work)
				if !over {
					close(finish)
				}
				pass(time.Second)
			})
		})
	}
}

func TestNewTryLooksForAPromptThatTheProgramDidNotReport(t *testing.T) {
	t.Parallel()
	for name, wrote := range map[string]bool{"and finds it": true, "and does not find it": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Refuse = refusesOnce()
				r.launch()
				r.turn("m0", "Earlier work.").next()
				pass(time.Second)
				m1 := r.turn("m1", "Do it.")
				failed := r.daemon.ends()[1]
				if failed.Reason != launcherwire.EndReasonFailed || failed.NextTry.IsZero() {
					t.Fatalf("the turn of m1 ended as %+v, want a failure with a new try", failed)
				}
				want := []string{"Earlier work.", "Do it.", "Do it."}
				if wrote {
					wrotePrompt(t, r, failed.Turn, "Do it.")
					want[2] = "API Error: 529 Overloaded"
				}
				pass(time.Minute)
				wantOnce(t, r, "Do it.")
				wantPrompts(t, r, want...)
				answer := m1.next()
				if started, ok := answer.(launcherwire.TurnStarted); !ok || (started.Turn == failed.Turn) != wrote {
					t.Fatalf("m1 got the answer %+v, want that the turn %s started it: %t", answer, failed.Turn, wrote)
				}
			})
		})
	}
}

type meddles struct {
	agentrun.Program
	placed, looked func()
	ending         func(*journal.Ending)
}

func (p meddles) Place(conversation string, sought agentrun.Sought) (agentrun.Place, error) {
	place, err := p.Program.Place(conversation, sought)
	p.placed()
	return place, err
}

func (p meddles) Shows(conversation string, sent []string) (agentrun.Shown, error) {
	defer p.looked()
	return p.Program.Shows(conversation, sent)
}

func (p meddles) Ending(response acp.PromptResponse, err error) journal.Ending {
	ending := p.Program.Ending(response, err)
	p.ending(&ending)
	return ending
}

func TestPromptThatLandsWhileItsTextIsPreparedIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	for name, during := range map[string]bool{"before the runner looks": false, "after it looked": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.settings.NewTries = 0
				r.agent.Refuse = refusesOnce()
				var lands atomic.Bool
				var refused string
				r.wrap = func(program agentrun.Program) agentrun.Program {
					return meddles{program, func() {
						if lands.CompareAndSwap(true, false) {
							wrotePrompt(t, r, refused, "Do it.")
						}
					}, func() {}, func(*journal.Ending) {}}
				}
				r.launch()
				r.turn("m0", "Earlier work.").next()
				pass(time.Second)
				if answer := r.turn("m1", "Do it.").within(launcherwire.RepeatAfter + time.Second); answer != nil {
					t.Fatalf("the program refused m1, and m1 got the answer %+v", answer)
				}
				refused = r.daemon.ends()[1].Turn
				if during {
					lands.Store(true)
				} else {
					wrotePrompt(t, r, refused, "Do it.")
				}
				wantStarted(t, r.turn("m1", "Do it.").next(), refused)
				if lands.Load() {
					t.Fatal("the row did not come while the runner prepared the text, so this test shows nothing")
				}
				pass(time.Minute)
				wantOnce(t, r, "Do it.")
				wantPrompts(t, r, "Earlier work.", "Do it.")
			})
		})
	}
}

func TestNewTryWaitsForATimeThatMovedWhileItLooked(t *testing.T) {
	t.Parallel()
	for name, moved := range map[string]bool{"when the time stays": false, "when a turn of the program moves it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Refuse = refusesOnce()
				var holds, limited atomic.Bool
				looks, goes := make(chan struct{}), make(chan struct{})
				r.wrap = func(program agentrun.Program) agentrun.Program {
					return meddles{program, func() {}, func() {
						if holds.CompareAndSwap(true, false) {
							close(looks)
							<-goes
						}
					}, func(ending *journal.Ending) {
						if limited.CompareAndSwap(true, false) {
							ending.Error.RetryAt = time.Now().Add(time.Hour)
						}
					}}
				}
				r.launch()
				r.turn("m1", "Do it.").within(time.Second)
				holds.Store(true)
				<-looks
				due := time.Now()
				if moved {
					limited.Store(true)
					r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
					synctest.Wait()
					ends := r.daemon.ends()
					if due = ends[len(ends)-1].NextTry; len(ends) != 2 || due.Before(time.Now().Add(time.Hour-time.Minute)) {
						t.Fatalf("the daemon got the ends %+v, want a second one with a new try in an hour", ends)
					}
				}
				close(goes)
				pass(time.Until(due) - time.Minute)
				if prompts := r.prompts(); moved && len(prompts) != 1 {
					t.Fatalf("the model takes no request before %s, and the program got the prompts %q", due, prompts)
				}
				pass(2 * time.Minute)
				wantPrompts(t, r, "Do it.", "Do it.")
			})
		})
	}
}

func TestRowOfThePluginProvesNoOtherMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		finish := make(chan struct{})
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			switch runs++; runs {
			case 1:
				return turn.Reply("OK")
			case 2:
				return turn.Hold()
			}
			turn.Show()
			turn.Until(finish)
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m0", "Earlier work.").next()
		pass(time.Second)
		r.turn("m1", "Do it.").silent()
		first := r.running()
		if answer, busy := r.turn("m2", "Do it.").next().(launcherwire.TurnBusy); !busy {
			t.Fatalf("m2 has the text of m1 and got the answer %+v, want busy", answer)
		}
		pass(time.Second)
		r.crash()
		r.agent.Put(r.opened, "Do it.")
		pass(time.Second)
		r.launch()
		answer := r.turn("m1", "Do it.").next()
		if busy, ok := answer.(launcherwire.TurnBusy); !ok || busy.Turn == first {
			t.Fatalf("the plugin wrote m2, nobody wrote m1, and m1 has the same text and got the answer %+v: m1 is lost, want busy", answer)
		}
		close(finish)
		pass(time.Second)
		if answer, started := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted); !started || answer.Turn == first {
			t.Fatalf("m1 got the answer %+v, want a turn of its own", answer)
		}
	})
}

type unreadable struct {
	agentrun.Program
	fails *atomic.Bool
}

func (p unreadable) Shows(conversation string, sent []string) (agentrun.Shown, error) {
	if p.fails.Load() {
		return agentrun.Shown{}, errors.New("input/output error")
	}
	return p.Program.Shows(conversation, sent)
}

func TestMessageWaitsWhileTheConversationCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, during := range map[string]bool{"during another turn": true, "between two turns": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				finish := make(chan struct{})
				r, turn := diedInTheTurnOfM1(t, finish)
				wrotePrompt(t, r, turn, "Do it.")
				var fails atomic.Bool
				fails.Store(true)
				r.wrap = func(program agentrun.Program) agentrun.Program { return unreadable{program, &fails} }
				r.launch()
				if !during {
					close(finish)
					pass(time.Second)
				}
				sent := len(r.prompts())
				if running := r.running() != ""; running != during {
					t.Fatalf("another turn runs: %t, want %t", running, during)
				}
				if answer := r.turn("m1", "Do it.").within(launcherwire.RepeatAfter + time.Second); answer != nil {
					t.Fatalf("nobody can say whether the conversation shows m1, and it got the answer %+v", answer)
				}
				fails.Store(false)
				answer := r.turn("m1", "Do it.").next()
				if started, ok := answer.(launcherwire.TurnStarted); !ok || started.Turn != turn {
					t.Fatalf("the conversation shows the prompt of the turn %s for m1, and m1 got the answer %+v", turn, answer)
				}
				if during {
					close(finish)
				}
				pass(time.Minute)
				if prompts := r.prompts()[sent:]; len(prompts) != 0 {
					t.Fatalf("m1 had its turn, and after it the program got the prompts %q", prompts)
				}
				wantOnce(t, r, "Do it.")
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
		if state := r.daemon.last(); !state.Stopped || state.Turn == "" {
			t.Errorf("the daemon heard %+v, want the open turn as stopped", state)
		}
		r.crash()
		wantReasons(t, r, launcherwire.EndReasonStopped)
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
	})
}

func TestNewTryAfterARestartAsksForTheTaskAgain(t *testing.T) {
	t.Parallel()
	for name, sameKey := range map[string]bool{"in a new run": false, "in the same run after the launcher ended": true} {
		t.Run(name, func(t *testing.T) {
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
				if sameKey {
					r.runs--
				}
				r.launch()
				pass(time.Minute)
				wantPrompts(t, r, "Do it.", again)
			})
		})
	}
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
					r.worksFirst(finish)
					r.launch()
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
				wantPrompts(t, r, "Do it.", "show no answer for these tool calls", "show no answer for these tool calls", "Next.", "was interrupted")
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

type leavesOut struct {
	agentrun.Program
	unanswered func() ([]journal.Call, error)
}

func (l leavesOut) Unanswered(string) ([]journal.Call, error) { return l.unanswered() }

func TestACallThatTheProgramLeavesOutOfTheConversationIsNamedOnce(t *testing.T) {
	t.Parallel()
	ends := func(r *rig) {
		r.crash()
		r.launch()
	}
	for name, tc := range map[string]struct {
		end        func(*rig)
		unreadable error
	}{
		"the launcher died": {end: (*rig).dies},
		"the program ended": {end: ends},
		"the program ended, and nobody can read its conversation": {end: ends, unreadable: errors.New("the disk is full")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var open []journal.Call
				r.wrap = func(program agentrun.Program) agentrun.Program {
					return leavesOut{program, func() ([]journal.Call, error) { return open, tc.unreadable }}
				}
				runs := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if runs++; runs == 1 {
						open = []journal.Call{{ID: turn.Announce("send the report"), Title: "send the report"}}
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				synctest.Wait()
				tc.end(r)
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "was interrupted")
				if prompt := r.prompts()[1]; strings.Count(prompt, "- `send the report`") != 1 {
					t.Fatalf("the prompt after the end is %q, want it to name the call without an answer once", prompt)
				}
			})
		})
	}
}

func TestInterruptedWorkIsStillOwedWhenTheLauncherDiesAfterATurnOfTheProgram(t *testing.T) {
	t.Parallel()
	for name, sameKey := range map[string]bool{"in a new run": false, "in the same run": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				runs := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if runs++; runs == 1 {
						turn.Announce("send the report")
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				synctest.Wait()
				r.crash()

				died, own, copied := filepath.Join(t.TempDir(), "journal"), "", false
				r.daemon.onChange = func(state agentrun.State) {
					switch {
					case state.Turn != "" && own == "":
						own = state.Turn
					case state.Turn == "" && own != "" && !copied:
						copied = true
						if err := os.CopyFS(died, os.DirFS(r.settings.Journal)); err != nil {
							t.Error(err)
						}
					}
				}
				finish := make(chan struct{})
				r.worksFirst(finish)
				r.launch()
				close(finish)
				pass(time.Second)
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				if ends := r.daemon.ends(); !copied || len(ends) < 2 || ends[1].Turn != own || ends[1].Reason != launcherwire.EndReasonCompleted {
					t.Fatalf("the daemon got the ends %+v, want the completed turn %q of the program second, and the journal from right after it (%t)", ends, own, copied)
				}
				r.daemon.set(func(d *daemon) { d.onChange = nil })
				if err := errors.Join(os.RemoveAll(r.settings.Journal), os.Rename(died, r.settings.Journal)); err != nil {
					t.Fatal(err)
				}

				before := len(r.prompts())
				if sameKey {
					r.runs--
				}
				r.launch()
				pass(time.Hour)
				prompts := r.prompts()[before:]
				if len(prompts) != 1 || !strings.Contains(prompts[0], "was interrupted") || !strings.Contains(prompts[0], "- `send the report`") {
					t.Fatalf("the launcher died after the turn that the program started itself, and the next one sent the prompts %q, want one that goes on with the interrupted turn and names its call", prompts)
				}
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.launch()
				pass(time.Hour)
				if prompts := r.prompts()[before:]; len(prompts) != 1 {
					t.Fatalf("the work went on and completed, and after another start the program got the prompts %q", prompts[1:])
				}
			})
		})
	}
}

func TestMessageWaitsForTheInterruptedWork(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		away     time.Duration
		newTries int
		fails    bool
	}{
		"and is woken when it starts":                   {away: time.Second, newTries: 3},
		"and is repeated while nothing can be saved":    {away: 2*launcherwire.RepeatAfter + time.Second, newTries: 3},
		"and not for a new try, when it fails":          {away: time.Second, newTries: 3, fails: true},
		"and not any longer, when it fails without one": {away: time.Second, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.settings.NewTries = tc.newTries
				runs, recovered := 0, make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch runs++; runs {
					case 1:
						return turn.Hold()
					case 2:
						turn.Until(recovered)
						if tc.fails {
							return agentruntest.Overloaded()
						}
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				r.crash()
				own := false
				var back func()
				r.daemon.onChange = func(state agentrun.State) {
					own = own || state.Turn != ""
					if own && state.Turn == "" && back == nil {
						back = r.journalAway()
					}
				}
				finish := make(chan struct{})
				r.worksFirst(finish)
				r.launch()
				close(finish)
				pass(time.Second)
				if back == nil {
					t.Fatal("the journal was there all the time, so this test shows nothing")
				}
				time.AfterFunc(tc.away, back)
				for waited := launcherwire.RepeatAfter; waited < tc.away; waited += launcherwire.RepeatAfter {
					if answer := r.turn("m2", "And this.").within(launcherwire.RepeatAfter); answer != nil {
						t.Fatalf("the interrupted work cannot start yet, and the message got the answer %+v", answer)
					}
				}
				wantPrompts(t, r, "Do it.")
				answer := r.turn("m2", "And this.").within(launcherwire.RepeatAfter)
				if busy, ok := answer.(launcherwire.TurnBusy); !ok || busy.Turn != r.running() {
					t.Fatalf("the message that waited got the answer %+v, want busy with the turn %q that goes on with the interrupted work", answer, r.running())
				}
				synctest.Wait()
				wantPrompts(t, r, "Do it.", "was interrupted")
				close(recovered)
				synctest.Wait()
				if answer, started := r.turn("m2", "And this.").within(time.Second).(launcherwire.TurnStarted); !started {
					t.Fatalf("the turn for the interrupted work is over, and the message got the answer %+v, want that it started", answer)
				}
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "was interrupted", "And this.")
			})
		})
	}
}

func TestCallThatEndedJustBeforeTheLauncherDiedIsNotCalledUnanswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs, id := 0, ""
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			switch runs++; runs {
			case 1:
				id = turn.Call("send the report")
				return turn.Hold()
			case 2:
				turn.Close(id)
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		synctest.Wait()
		r.crash()
		r.launch()
		synctest.Wait()
		r.dies()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "was interrupted", "was interrupted")
		if prompt := r.prompts()[2]; !strings.Contains(prompt, "The saved records show no answer for these tool calls, so they can have had their effect or not:\n\n- `send the report`") || strings.Contains(prompt, "never got") {
			t.Fatalf("the call had its answer, which nobody could save, and the prompt is %q, want it to say only what the saved records show", prompt)
		}
	})
}

// A program sends the calls of a subagent on the subagent's own session, or marks them on the agent's.
func TestTheOpenCallsOfASubagentAreNotTheAgents(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs > 1 {
				return agentruntest.Outcome{}
			}
			call := turn.Call("explore")
			made := func(title string) map[string]any {
				return map[string]any{"sessionUpdate": "tool_call", "toolCallId": title, "status": "pending", "kind": "execute", "title": title}
			}
			r.agent.SendFrom(r.opened+":subagent:1", made("drop the table"))
			marked := made("drop the index")
			marked["_meta"] = map[string]any{"claudeCode": map[string]any{"parentToolUseId": call}}
			r.agent.Send(marked)
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.crash()
		r.launch()
		wantPrompts(t, r, "Do it.", "show no answer for these tool calls")
		if prompt := r.prompts()[1]; strings.Count(prompt, "\n- `") != 1 || !strings.Contains(prompt, "- `explore`") {
			t.Errorf("the prompt is %q, want it to name only the agent's own call", prompt)
		}
	})
}

func TestTheWaitForASubagentIsNamedAfterTheProgramDied(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs > 1 {
				return agentruntest.Outcome{}
			}
			turn.Return(turn.Delegate("read the log", nil), "completed")
			turn.Delegate("watch the log", map[string]any{"is_backgrounded": true})
			turn.Delegate("look for the cause", nil)
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.crash()
		r.launch()
		wantPrompts(t, r, "Do it.", "show no answer for these tool calls")
		if prompt := r.prompts()[1]; strings.Count(prompt, "\n- `") != 1 || !strings.Contains(prompt, "- `look for the cause`") {
			t.Errorf("the prompt is %q, want it to name only the call that still waited for its subagent", prompt)
		}
	})
}

func TestCallsThatOnlyTheConversationShowsAreAllNamed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		play func(*rig, *agentruntest.Turn)
		own  bool
		late bool
		want []string
	}{
		"beside the prompt of a subagent": {
			play: func(_ *rig, turn *agentruntest.Turn) {
				turn.Call("send the report")
				turn.Instruct(turn.Call("explore"), "Look around.")
			},
			want: []string{"send the report", "explore"},
		},
		"after a turn of the program": {
			play: func(_ *rig, turn *agentruntest.Turn) { turn.Call("send the report") },
			own:  true,
			want: []string{"send the report"},
		},
		"after a turn of the program that ends when the conversation is open": {
			play: func(_ *rig, turn *agentruntest.Turn) { turn.Call("send the report") },
			own:  true,
			late: true,
			want: []string{"send the report"},
		},
		"without an ID": {
			play: func(r *rig, _ *agentruntest.Turn) {
				r.agent.CallWithoutID(r.opened, "send the report")
				r.agent.CallWithoutID(r.opened, "send the summary")
			},
			want: []string{"send the report", "send the summary"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				runs := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if runs++; runs == 1 {
						tc.play(r, turn)
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				synctest.Wait()
				finish := make(chan struct{})
				if tc.own {
					r.worksFirst(finish)
				}
				if !tc.late {
					close(finish)
				}
				r.dies()
				if tc.late {
					pass(time.Second)
					close(finish)
				}
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "was interrupted")
				for _, title := range tc.want {
					if prompt := r.prompts()[1]; strings.Count(prompt, "- `"+title+"`") != 1 {
						t.Errorf("the conversation shows no answer for the call %q, and the prompt is %q, want it to name the call once", title, prompt)
					}
				}
			})
		})
	}
}

func TestCallOfAFinishedTurnOfTheProgramIsForgotten(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ atOnce, overlaps bool }{
		"in the middle of a run":            {},
		"before the conversation is open":   {atOnce: true},
		"from before to after it is opened": {atOnce: true, overlaps: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish := make(chan struct{})
				work := func() {
					r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Announce("an old command")
						if tc.overlaps {
							turn.Until(finish)
						}
						return agentruntest.Outcome{}
					})
				}
				r.launch()
				r.turn("m0", "Earlier work.").next()
				pass(time.Second)
				if tc.atOnce {
					if err := r.end(); err != nil {
						t.Fatal(err)
					}
					r.wrap = func(program agentrun.Program) agentrun.Program {
						r.wrap = nil
						return worksAtOnce{program, work}
					}
					r.launch()
				}
				pass(time.Second)
				close(finish)
				if !tc.atOnce {
					work()
				}
				pass(time.Second)
				wantReasons(t, r, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
				runs := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if runs++; runs == 1 {
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				r.turn("m1", "Do it.").next()
				synctest.Wait()
				r.crash()
				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, "Earlier work.", "Do it.", "was interrupted")
				if prompt := r.prompts()[2]; strings.Contains(prompt, "an old command") {
					t.Fatalf("the prompt is %q, and the call in it is from an earlier turn, which completed", prompt)
				}
			})
		})
	}
}
