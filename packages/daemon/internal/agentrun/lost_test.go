package agentrun_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

const (
	began   = "The program that runs you ended, and was started again."
	ran     = "\n\nThese background jobs of yours still ran then. Their results are not known, and a command among them may still run:\n"
	done    = "\n\nThese background jobs of yours had ended before, and their results may not have reached you:\n"
	advice  = "\n\nLook at what each job did before you start it again."
	anew    = "\n\nYou were started anew. So first run `dispatch task start` again, also when the text of your task is already in this conversation: without that, a report of yours is refused."
	livesOn = "while the launcher and its adapter live on"
	promise = "Your background job One ended. Its result is still to come."
)

func (r *rig) starts(names ...string) {
	r.t.Helper()
	play := r.agent.Play
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		r.jobsRun(names...)
		return turn.Reply("Started.")
	}
	r.turn("m-start-"+names[0], "Start them.").next()
	pass(time.Minute)
	r.agent.Play = play
}

func afterDeath(death string) string {
	if death == livesOn {
		return advice
	}
	return advice + anew
}

func wantTexts(t *testing.T, r *rig, want ...string) {
	t.Helper()
	if got := r.prompts(); !slices.Equal(got, want) {
		t.Fatalf("the prompts are %q, want %q", got, want)
	}
}

// The agent can wait for a job that ran when the program died, and nothing else would wake it.
func TestTheJobsThatRanWhenTheProgramDiedAreToldOnce(t *testing.T) {
	t.Parallel()
	for name, dies := range map[string]func(*rig){
		"with the launcher": (*rig).dies,
		"under the launcher": func(r *rig) {
			r.crash()
			r.launch()
		},
		livesOn: func(r *rig) {
			r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"died": true}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.launch()
				r.starts("One", "Two")
				wantHeld(t, r, "job:One", "job:Two")
				dies(r)
				pass(time.Hour)
				wantTexts(t, r, "Start them.", began+ran+"\n- job One\n- job Two"+afterDeath(name))
				wantHeld(t, r)
				r.dies()
				pass(time.Hour)
				wantPrompts(t, r, "Start them.", "still ran then")
			})
		})
	}
}

func TestASecondDeathBeforeTheAgentReadsOfTheFirstBringsTheSameMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.starts("One")
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() }
		r.dies()
		pass(time.Minute)
		r.agent.Play = nil
		r.dies()
		pass(time.Hour)
		message := began + ran + "\n- job One" + advice + anew
		if got := r.agent.Shown(r.opened); len(got) != 3 || got[0] != "Start them." || !strings.Contains(got[1], "was interrupted") || got[2] != message {
			t.Fatalf("the conversation shows %q, want the message about the turn and then once %q", got, message)
		}
		wantHeld(t, r)
	})
}

func TestASecondDeathInTheTurnThatReadsOfTheFirstDoesNotTellItAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.starts("One")
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.dies()
		pass(time.Millisecond)
		r.agent.Play = nil
		r.dies()
		pass(time.Hour)
		wantShown(t, r, began+ran+"\n- job One"+advice+anew, 1)
		wantHeld(t, r)
	})
}

// After a stop nothing starts by itself. The next turn that begins for another reason brings the word about the jobs: that of
// the next message, or the new try of the turn that was at work in the death.
func TestTheNextTurnNamesTheJobsThatADeathTook(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		ends, again bool
		works, then func(r *rig)
		next        string
	}{
		"the stopped turn had ended":      {ends: true, next: "\nGo on."},
		"the stopped turn was still open": {next: "\nGo on."},
		"the program had a turn of its own then": {ends: true, works: func(r *rig) {
			r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Another job ended.") })
		}, next: "\nGo on."},
		"the program was in a turn of its own": {ends: true, works: func(r *rig) {
			go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() })
		}, next: "\nGo on."},
		"the program tells of the job itself": {ends: true, then: func(r *rig) {
			r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} })
		}, next: "\nGo on."},
		"a compaction came first":                 {ends: true, then: func(r *rig) { r.compact() }, next: "\nGo on."},
		"two compactions came first":              {ends: true, then: func(r *rig) { r.compact(); pass(time.Hour); r.compact() }, next: "\nGo on."},
		"a turn after the stop was still at work": {ends: true, again: true, next: "was interrupted"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.launch()
				r.starts("One")
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					outcome := turn.Hold()
					if !test.ends {
						time.Sleep(time.Minute)
					}
					return outcome
				}
				r.stopTurn(r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn)
				pass(time.Second)
				if test.again {
					r.turn("m-2", "Do this.").next()
					pass(time.Second)
				}
				r.agent.Play = nil
				if test.works != nil {
					test.works(r)
					pass(time.Minute)
				}
				before := len(r.prompts())
				r.dies()
				pass(time.Hour)
				if !test.again {
					if got := r.prompts()[before:]; len(got) != 0 {
						t.Fatalf("a person stopped the work, and after its restart the launcher sent %q", got)
					}
					if test.then != nil {
						test.then(r)
						pass(time.Hour)
						before = len(r.prompts())
					}
					wantHeld(t, r, "job:One")
					r.turn("m-9", "Go on.").next()
					pass(time.Hour)
				}
				got := r.prompts()[before:]
				if len(got) != 1 || !strings.HasPrefix(got[0], began+ran+"\n- job One"+advice+anew+"\n") || !strings.Contains(got[0], test.next) {
					t.Fatalf("after the death the prompts are %q, want one with the word about the job before %q", got, test.next)
				}
				wantHeld(t, r)
			})
		})
	}
}

// The turn that brings the word about the jobs ends well before the launcher looks for the word in the conversation. The
// journal lets the jobs go with that end, so a death right after it brings the word neither again nor in a turn of its own.
func TestTheWordOfAGoodTurnIsNotSaidAgainAfterADeathRightAfterIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.starts("One")
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.stopTurn(r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn)
		pass(time.Second)
		r.agent.Play = nil
		r.dies()
		pass(time.Hour)
		wantHeld(t, r, "job:One")
		r.turn("m-9", "Go on.").next()
		synctest.Wait()
		if got := r.prompts(); len(got) != 3 || !strings.HasPrefix(got[2], began+ran+"\n- job One") || r.running() != "" {
			t.Fatalf("the prompts are %q and the turn %q runs, want the word about the job before Go on. in a turn that ended", got, r.running())
		}
		before := len(r.prompts())
		r.dies()
		pass(time.Hour)
		if got := r.prompts()[before:]; len(got) != 0 {
			t.Fatalf("the turn that brought the word about the job ended well, and after a death right after it the launcher sent %q", got)
		}
		wantHeld(t, r)
	})
}

func TestTheNextDeathDoesNotNameTheJobsOfTheLastOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		died := map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"died": true}}
		for _, name := range []string{"One", "Two"} {
			r.starts(name)
			r.agent.Send(died)
			pass(time.Hour)
		}
		wantTexts(t, r, "Start them.", began+ran+"\n- job One"+advice, "Start them.", began+ran+"\n- job Two"+advice)
	})
}

func TestTheDeathInATurnGoesIntoThatTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering = true
		r.launch()
		r.starts("One")
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.jobsRun("One", "Two")
			r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"died": true}})
			turn.Say("I read: " + <-turn.Steers())
			return agentruntest.Outcome{}
		}
		r.turn("m-1", "Do it.").next()
		pass(time.Hour)
		wantTexts(t, r, "Start them.", "Do it.")
		wantShown(t, r, began+ran+"\n- job One\n- job Two"+advice, 1)
		wantHeld(t, r)
	})
}

// A restart in the turn after the death finds in the journal what the agent did not read yet.
func TestAJobThatRanIsNotForgottenWhenATurnEndsBeforeTheAgentReadsOfIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.starts("One")
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				turn.Show()
			}
			return turn.Hold()
		}
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"died": true}})
		pass(time.Minute)
		wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
		pass(time.Minute)
		wantHeld(t, r, "job:One")
	})
}

// A job runs at a person's stop, a death then takes it, and the person types a command that asks the model nothing. The launcher steers a word only into a turn that has asked the model, so the command runs alone, and a death
// in it leaves nothing unread. The word reaches the agent once, with the person's next message.
func TestAWordGoesOnlyIntoATurnThatAskedTheModel(t *testing.T) {
	t.Parallel()
	for name, dies := range map[string]func(r *rig){
		"the command ends":        nil,
		"the program dies in it":  func(r *rig) { r.crash(); r.launch() },
		"the launcher dies in it": func(r *rig) { r.dies() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.agent.Steering, r.agent.Commands, r.agent.Local = true, []string{"usage"}, []string{"usage"}
				r.launch()
				r.starts("One")
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Do it." {
						turn.Show()
						return turn.Hold()
					}
					return turn.Reply("OK")
				}
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Minute)
				wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
				pass(time.Minute)
				r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"died": true}})
				pass(time.Minute)
				wantHeld(t, r, "job:One")
				before := len(r.prompts())
				r.turn("m-2", "/usage").next()
				pass(100 * time.Millisecond)
				if dies != nil {
					dies(r)
				}
				pass(time.Minute)
				if got := r.prompts()[before:]; len(got) != 1 || got[0] != "/usage" {
					t.Fatalf("after the stop a person typed /usage, and the program got %q", got)
				}
				r.turn("m-3", "Go on.").next()
				pass(time.Minute)
				got := r.prompts()[before+1:]
				if all := strings.Join(got, "\n"); strings.Count(all, "job One") != 1 || !strings.Contains(all, "Go on.") || strings.Contains(all, "you have not read yet") {
					t.Fatalf("after /usage the person wrote Go on., and the program got %q; want the word about job One once, with it", got)
				}
				wantHeld(t, r)
			})
		})
	}
}

func TestTheJobsOfATurnInWhichTheProgramDiedAreInTheJournalWhenItEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, script := scripted(t)
		script.took = []agentrun.Job{{ID: "job:One", Name: "job One"}, {ID: "job:Two", Name: "job Two", Blocks: []acp.ContentBlock{acp.TextBlock(result)}}}
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return agentruntest.Outcome{Error: &acp.RequestError{Code: 1001, Message: "The program was killed."}}
		}
		r.turn("m-1", "Do it.").next()
		pass(time.Millisecond)
		wantHeld(t, r, "job:One", "job:Two")
		script.failed.Store(false)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("OK") }
		r.dies()
		pass(time.Hour)
		if got := r.prompts(); !strings.Contains(strings.Join(got[1:], "\n"), ran+"\n- job One"+done+"\n- job Two") {
			t.Errorf("the prompts are %q, want that One ran and that Two had ended", got)
		}
		wantHeld(t, r)
	})
}

// A stop can end a command after the turn, and the program says no end of it.
func TestAJobThatEndedUnsaidIsNotToldAsLost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.starts("One")
		r.jobsRun()
		pass(time.Second)
		wantHeld(t, r)
		r.dies()
		pass(time.Hour)
		wantTexts(t, r, "Start them.")
	})
}

func TestAJobThatEndsInItsTurnWritesNothingToTheJournal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		file := func() os.FileInfo {
			info, err := os.Stat(filepath.Join(r.settings.Journal, "state.json"))
			if err != nil {
				t.Error(err)
			}
			return info
		}
		var before, after os.FileInfo
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			time.Sleep(time.Minute)
			before = file()
			r.jobsRun("One")
			time.Sleep(time.Minute)
			r.jobsRun()
			time.Sleep(time.Minute)
			after = file()
			return agentruntest.Outcome{}
		}
		r.turn("m-1", "Do it.").next()
		pass(time.Hour)
		if !os.SameFile(before, after) {
			t.Error("the journal was written for a job that ended in its turn")
		}
		wantHeld(t, r)
	})
}

// The line that a subagent ended is not its result. Codex has that only in its memory until the model's next
// tool call.
func TestAResultThatOnlyTheProgramHadIsToldAsLostAfterADeath(t *testing.T) {
	t.Parallel()
	for name, dies := range map[string]func(*rig){
		"with the launcher": (*rig).dies,
		livesOn: func(r *rig) {
			r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"died": true}})
		},
	} {
		for when, idle := range map[string]bool{"after the agent read that it is still to come": true, "in a turn, before that": false} {
			t.Run(name+", "+when, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r, s := scripted(t)
					s.untold.Store(promise)
					r.launch()
					r.starts("One")
					want := []string{"Start them.", promise}
					if !idle {
						want[1] = "Do it."
						r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
							if turn.Text() != "Do it." {
								return turn.Reply("OK")
							}
							turn.Show()
							return turn.Hold()
						}
						r.turn("m-1", "Do it.").next()
					}
					r.sendJob(map[string]any{"id": "job:One", "name": "job One", "untold": true})
					pass(time.Minute)
					wantTexts(t, r, want...)
					wantHeld(t, r, "job:One")
					dies(r)
					pass(time.Minute)
					if turn := r.daemon.last().Turn; turn != "" {
						wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
					}
					pass(time.Hour)
					r.turn("m-9", "Go on.").next()
					pass(time.Hour)
					got := r.prompts()
					if said := strings.Count(strings.Join(got, "\n"), began+done+"\n- job One"+advice); said != 1 {
						t.Fatalf("the prompts say %d times that the result may be lost: %q", said, got)
					}
					if said := len(got) - len(slices.DeleteFunc(slices.Clone(got), func(prompt string) bool { return prompt == promise })); idle && said != 1 || !idle && said != 0 {
						t.Errorf("the prompts %q promise the result %d times", got, said)
					}
					wantHeld(t, r)
				})
			})
		}
	}
}

// Only what the dead program had is lost. The launcher itself has the result of a command.
func TestAResultThatTheLauncherHasOutlivesTheProgram(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		r.launch()
		r.starts("Two")
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				turn.Show()
				turn.Until(finish)
				return agentruntest.Outcome{}
			}
			return turn.Reply("Done.")
		}
		r.turn("m-1", "Do it.").next()
		r.jobEnds("job:call_1", result)
		r.sendJob(map[string]any{"id": "job:One", "name": "job One", "untold": true})
		s.untold.Store("")
		r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"died": true}})
		pass(time.Minute)
		close(finish)
		pass(time.Hour)
		wantTexts(t, r, "Start them.", "Do it.", began+ran+"\n- job Two"+advice+"\n"+result)
		wantHeld(t, r)
	})
}

func TestAnotherConversationHearsNothingOfTheJobs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.starts("One")
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.opened = ""
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Start them.")
		wantHeld(t, r)
	})
}
