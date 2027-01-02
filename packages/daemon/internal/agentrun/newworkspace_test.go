package agentrun_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// onANewDisk is an agent that worked before its disk was lost. Its conversation goes on, and its journal is gone.
func onANewDisk(t *testing.T) (r *rig, made time.Time) {
	t.Helper()
	r = start(t)
	r.turn("m0", "Earlier work.").next()
	pass(time.Second)
	if err := r.end(); err != nil {
		t.Fatal(err)
	}
	pass(time.Hour)
	if err := errors.Join(os.RemoveAll(r.settings.Journal), os.RemoveAll(r.settings.Saved)); err != nil {
		t.Fatal(err)
	}
	made = time.Now().UTC()
	r.settings.NewWorkspace = made
	return r, made
}

func wantNewWorkspace(t *testing.T, r *rig, made time.Time, says ...bool) {
	t.Helper()
	prompts := r.prompts()
	if len(prompts) != len(says) {
		t.Fatalf("the program got %d prompts, want %d: %q", len(prompts), len(says), prompts)
	}
	for i, want := range says {
		if got := strings.HasPrefix(prompts[i], "Your workspace was made anew at "+made.Format(time.RFC3339)+". ") && strings.Contains(prompts[i], "are gone"); got != want {
			t.Errorf("prompt %d says that the workspace is new: %t, want %t: %q", i+1, got, want, prompts[i])
		}
	}
}

func TestTheNextPromptSaysOnceThatTheWorkspaceIsNew(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, made := onANewDisk(t)
		r.launch()
		pass(time.Hour)
		wantNewWorkspace(t, r, made, false)
		r.turn("m1", "Do it.").next()
		pass(time.Second)
		r.turn("m2", "Go on.").next()
		pass(time.Second)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		r.turn("m3", "And this.").next()
		pass(time.Second)
		wantPrompts(t, r, "Earlier work.", "Do it.", "Go on.", "And this.")
		wantNewWorkspace(t, r, made, false, true, false, false)
	})
}

func TestTheNextPromptSaysOnceThatThePodWasFull(t *testing.T) {
	t.Parallel()
	const memory, disk = "Your pod ran out of memory and was ended.", "Your pod used too much of its own disk and was ended."
	for name, tc := range map[string]struct {
		what, says, advice string
		cut, newDisk       bool
	}{
		"memory, in a turn":                     {what: shimwire.PodFilledMemory, says: memory, advice: "in CI or where your deployment's instructions say.", cut: true},
		"memory, in a turn, with the disk gone": {what: shimwire.PodFilledMemory, says: memory, advice: "in CI or where your deployment's instructions say.", cut: true, newDisk: true},
		"memory, between two turns":             {what: shimwire.PodFilledMemory, says: memory, advice: "in CI or where your deployment's instructions say."},
		"disk":                                  {what: shimwire.PodFilledDisk, says: disk, advice: "Keep large files under $TMPDIR, on the issue's volume."},
		"what a later daemon may name":          {what: "sockets"},
		"no full pod":                           {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				if tc.cut {
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Show()
						turn.Call("make test")
						return turn.Hold()
					}
				}
				r.launch()
				r.turn("m0", "Earlier work.")
				pass(time.Second)
				r.crash()
				r.agent.Play = nil
				if tc.newDisk {
					if err := errors.Join(os.RemoveAll(r.settings.Journal), os.RemoveAll(r.settings.Saved)); err != nil {
						t.Fatal(err)
					}
				}
				r.settings.PodFilled, r.settings.CutTurn = shimwire.LauncherPodFilled{At: time.Now().UTC(), What: tc.what}, tc.cut
				pass(time.Minute)
				r.launch()
				pass(time.Hour)
				if got := len(r.prompts()); got != 1 && !tc.cut {
					t.Fatalf("the program got %d prompts before the next message, want 1: the note starts no turn of its own", got)
				}
				r.turn("m1", "Go on.")
				pass(time.Hour)
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.launch()
				r.turn("m2", "And this.")
				pass(time.Hour)
				prompts := r.prompts()
				for i, prompt := range prompts {
					want := i == 1 && tc.says != ""
					if got := strings.HasPrefix(prompt, tc.says) && strings.Contains(prompt, tc.advice) && tc.says != ""; got != want {
						t.Errorf("prompt %d of %d says that the pod was full: %t, want %t: %q", i+1, len(prompts), got, want, prompt)
					}
				}
				if all := strings.Join(prompts, "\n"); strings.Count(all, "Your pod ") != min(1, len(tc.says)) || !strings.Contains(all, "And this.") {
					t.Errorf("the prompts are %q, want the full pod in one of them at most, and the last message", prompts)
				}
			})
		})
	}
}

func TestATurnThatWasCutOffTogetherWithItsDiskGoesOnOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ cut, kept, goesOn bool }{
		"the daemon saw the turn open":            {cut: true, goesOn: true},
		"the daemon saw no open turn":             {},
		"the journal is there and says it better": {cut: true, kept: true, goesOn: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				runs := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if runs++; runs == 1 {
						turn.Answer(turn.Call("ls"))
						turn.Call("make deploy")
						return turn.Hold()
					}
					return turn.Reply("Done.")
				}
				r.launch()
				r.turn("m0", "Earlier work.").next()
				pass(time.Second)
				r.crash()
				pass(time.Hour)
				told := r.daemon.ends()
				if !tc.kept {
					if err := errors.Join(os.RemoveAll(r.settings.Journal), os.RemoveAll(r.settings.Saved)); err != nil {
						t.Fatal(err)
					}
				}
				made := time.Now().UTC()
				r.settings.NewWorkspace, r.settings.CutTurn = made, tc.cut
				r.launch()
				pass(time.Hour)
				if !tc.goesOn {
					wantPrompts(t, r, "Earlier work.")
					return
				}
				wantPrompts(t, r, "Earlier work.", "A turn of yours was interrupted")
				wantNewWorkspace(t, r, made, false, true)
				if got := r.prompts()[1]; !strings.Contains(got, "- `make deploy`") || strings.Contains(got, "- `ls`") || !strings.Contains(got, again) {
					t.Errorf("the prompt is %q, want it to name the one call without an answer, and the new launch", got)
				}
				if ends := r.daemon.ends()[len(told):]; !tc.kept && (len(ends) != 1 || ends[0].Reason != launcherwire.EndReasonCompleted) {
					t.Errorf("the daemon heard of the ends %+v, want the one of the new turn", ends)
				}
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.launch()
				pass(time.Hour)
				if got := r.prompts(); len(got) != 2 {
					t.Errorf("the program got %d prompts after one more start, want 2: %q", len(got), got)
				}
			})
		})
	}
}

// A message that begins with a path is a plain message, so it brings the words about the new workspace. A command of the
// program gets none: words before it would make it a prompt to the model.
func TestAMessageThatBeginsWithAPathSaysThatTheWorkspaceIsNew(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, made := onANewDisk(t)
		r.agent.Commands = []string{"context"}
		r.launch()
		pass(time.Hour)
		r.turn("m1", "/context").next()
		pass(time.Second)
		r.turn("m2", "/srv/app is broken. Repair it.").next()
		pass(time.Second)
		wantPrompts(t, r, "Earlier work.", "/context", "/srv/app is broken. Repair it.")
		wantNewWorkspace(t, r, made, false, false, true)
	})
}

// endsBetweenLooks plays a turn that ends before the runner looks into the conversation a second time.
func endsBetweenLooks(turn *agentruntest.Turn) agentruntest.Outcome {
	time.Sleep(10 * time.Millisecond)
	return turn.Reply("Done.")
}

func TestAStopRightAfterTheTurnThatToldOfTheNewWorkspaceDoesNotLetItBeSaidAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, made := onANewDisk(t)
		r.agent.Play = endsBetweenLooks
		r.launch()
		r.turn("m1", "Do it.")
		pass(20 * time.Millisecond)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.settings.NewWorkspace = time.Time{}
		r.launch()
		r.turn("m2", "Go on.").next()
		pass(time.Second)
		wantPrompts(t, r, "Earlier work.", "Do it.", "Go on.")
		wantNewWorkspace(t, r, made, false, true, false)
	})
}

func TestTheAgentHearsOfItsNewWorkspaceUntilTheConversationShowsIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		play func(*agentruntest.Turn) agentruntest.Outcome
		ends func(r *rig)
		says []bool
	}{
		// The program has written lines of its own by then, so the next start does not find the workspace newer.
		"its launcher dies before that": {(*agentruntest.Turn).Hold, func(r *rig) {
			r.settings.NewWorkspace = time.Time{}
			r.agent.Play = nil
			r.dies()
		}, []bool{false, true, true, false}},
		"a person stops the turn after that": {func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}, func(r *rig) {
			r.stopTurn(r.running()).next()
			r.agent.Play = nil
		}, []bool{false, true, false}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, made := onANewDisk(t)
				r.agent.Play = tc.play
				r.launch()
				r.turn("m1", "Do it.")
				pass(time.Second)
				tc.ends(r)
				pass(time.Minute)
				r.turn("m2", "Go on.").next()
				pass(time.Second)
				wantNewWorkspace(t, r, made, tc.says...)
			})
		})
	}
}

func TestAPromptThatNeverReachedTheModelSaysAgainThatTheWorkspaceIsNew(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, made := onANewDisk(t)
		refused := false
		r.agent.Refuse = func(prompt string) *acp.RequestError {
			if refused || !strings.HasSuffix(prompt, "Do it.") {
				return nil
			}
			refused = true
			return agentruntest.Overloaded().Error
		}
		r.launch()
		r.turn("m1", "Do it.")
		pass(time.Hour)
		wantPrompts(t, r, "Earlier work.", "Do it.", "Do it.")
		wantNewWorkspace(t, r, made, false, true, true)
	})
}

func TestThePromptRightAfterOneThatNeverReachedTheModelSaysAgainThatTheWorkspaceIsNew(t *testing.T) {
	t.Parallel()
	for name, never := range map[string]func(r *rig){
		"the program refuses it": func(r *rig) {
			r.agent.Refuse = func(string) *acp.RequestError { return agentruntest.Overloaded().Error }
			r.turn("m1", "Do it.")
			synctest.Wait()
			r.agent.Refuse = nil
		},
		"a person stops it": func(r *rig) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold().WithoutRow() }
			r.turn("m1", "Do it.").silent()
			r.stopTurn(r.running()).next()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, made := onANewDisk(t)
				r.settings.NewTries = 0
				r.launch()
				never(r)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					time.Sleep(10 * time.Millisecond)
					turn.Say("Done.")
					return agentruntest.Outcome{}.WithoutRow()
				}
				pass(time.Second)
				r.turn("m2", "Do it.")
				pass(20 * time.Millisecond)
				r.turn("m3", "Go on.")
				pass(time.Minute)
				wantPrompts(t, r, "Earlier work.", "Do it.", "Do it.", "Go on.")
				wantNewWorkspace(t, r, made, false, true, true, false)
			})
		})
	}
}

func TestAMessageThatTheConversationShowsBehindTheNewWorkspaceIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, made := onANewDisk(t)
		var show func()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.HasSuffix(turn.Text(), "Do it.") {
				show = turn.Show
				return turn.Hold()
			}
			turn.Show()
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").silent()
		r.crash()
		show()
		pass(time.Second)
		r.launch()
		if answer, started := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted); !started {
			t.Fatalf("m1 got the answer %+v, want that it started: the conversation shows it", answer)
		}
		pass(time.Minute)
		wantPrompts(t, r, "Earlier work.", "Do it.", "was interrupted")
		wantNewWorkspace(t, r, made, false, true, true)
	})
}
