package agentrun_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

const canStart = "The task that you asked for can start now. Read it with `dispatch start-task`."

type asking struct {
	*rig
	turns  map[string]func(*agentruntest.Turn) agentruntest.Outcome
	starts int
}

func newAsking(t *testing.T) *asking {
	t.Helper()
	a := &asking{rig: newRig(t)}
	a.turns = map[string]func(*agentruntest.Turn) agentruntest.Outcome{"Do it.": a.asks, canStart: a.asks}
	a.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if play := a.turns[turn.Text()]; play != nil {
			return play(turn)
		}
		return agentruntest.Outcome{}
	}
	a.daemon.answer = agentrun.StartAnswer{Wait: "The project is paused."}
	return a
}

func (a *asking) asks(*agentruntest.Turn) agentruntest.Outcome {
	if _, may := a.startTask().(launcherwire.MayStart); may {
		a.starts++
	}
	return agentruntest.Outcome{}
}

func (a *asking) mustWait() {
	a.t.Helper()
	a.launch()
	a.turn("m1", "Do it.").next()
	pass(time.Second)
	if a.starts != 0 || !a.daemon.last().WantsTask {
		a.t.Fatalf("the agent started %d times, and the state is %+v, want no start and an open question", a.starts, a.daemon.last())
	}
}

func startAsking(t *testing.T) *asking {
	t.Helper()
	a := newAsking(t)
	a.mustWait()
	return a
}

func (a *asking) asksWithoutAnAnswer() {
	line, err := json.Marshal(launcherwire.StartTaskRequest{ID: uuid.NewString()})
	if err != nil {
		a.t.Error(err)
	}
	if _, err := a.listener.dial().Write(append(line, '\n')); err != nil {
		a.t.Error(err)
	}
}

func (a *asking) answers(key string) {
	a.t.Helper()
	answer, err := json.Marshal(launcherwire.SavedAnswer{Status: http.StatusOK, Body: receipt, At: time.Now().UTC()})
	if err := errors.Join(err, os.WriteFile(filepath.Join(a.settings.Saved, key+launcherwire.SavedAnswerSuffix), answer, 0o600)); err != nil {
		a.t.Error(err)
	}
}

func (a *asking) mayStart() {
	a.daemon.set(func(d *daemon) { d.answer, d.down = agentrun.StartAnswer{Launch: firstLaunch}, false })
}

func (a *asking) wantOneStart(prompts ...string) {
	a.t.Helper()
	pass(time.Hour)
	wantPrompts(a.t, a.rig, prompts...)
	if a.starts != 1 || a.daemon.last().WantsTask {
		a.t.Fatalf("the agent started %d times, and the state is %+v, want one start and no open question", a.starts, a.daemon.last())
	}
}

func TestAnAgentThatMustWaitStartsInOneTurnWhenItsTaskCanStart(t *testing.T) {
	t.Parallel()
	for name, waits := range map[string]func(*daemon){
		"the daemon says wait": func(*daemon) {},
		"no task is there":     func(d *daemon) { d.answer = agentrun.StartAnswer{} },
		"the daemon is away":   func(d *daemon) { d.down = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a := newAsking(t)
				waits(a.daemon)
				a.mustWait()
				pass(time.Hour)
				wantPrompts(t, a.rig, "Do it.")
				a.mayStart()
				a.wantOneStart("Do it.", canStart)
			})
		})
	}
}

func TestTheLauncherAsksAgainAfterHalfAMinuteAndThenLessOften(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := startAsking(t)
		a.turns["Ask again."] = a.asks
		gaps := func(count int) (gaps []time.Duration) {
			asked := a.daemon.asked()
			for i := len(asked) - count; i < len(asked); i++ {
				gaps = append(gaps, asked[i].Sub(asked[i-1]))
			}
			return gaps
		}
		pass(18 * time.Minute)
		want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}
		if len(a.daemon.asked()) != 1+len(want) || !slices.Equal(gaps(len(want)), want) {
			t.Fatalf("the daemon was asked at %v, want these times between the questions: %v", a.daemon.asked(), want)
		}
		a.turn("m2", "Ask again.").next()
		pass(100 * time.Second)
		if got := gaps(2); !slices.Equal(got, want[:2]) {
			t.Fatalf("after a new question of the agent the launcher asked again after %v, want %v", got, want[:2])
		}
	})
}

func TestTheLauncherAsksAtOnceWhenTheDaemonIsConnected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := startAsking(t)
		pass(10 * time.Minute)
		a.mayStart()
		synctest.Wait()
		wantPrompts(t, a.rig, "Do it.")
		a.daemon.orders().Connected()
		synctest.Wait()
		wantPrompts(t, a.rig, "Do it.", canStart)
		a.wantOneStart("Do it.", canStart)
		asked := len(a.daemon.asked())
		a.daemon.orders().Connected()
		pass(time.Hour)
		if len(a.daemon.asked()) != asked {
			t.Fatalf("the launcher asked %d times for an agent that wants no task", len(a.daemon.asked())-asked)
		}
	})
}

func TestAConnectionThatComesBackDuringTheAgentsQuestionBringsTheNextOneAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newAsking(t)
		a.daemon.set(func(d *daemon) { d.down, d.askTakes = true, 10*time.Second })
		a.launch()
		a.turn("m1", "Do it.").next()
		pass(5 * time.Second)
		a.daemon.orders().Connected()
		pass(6 * time.Second)
		if asked := len(a.daemon.asked()); asked != 2 {
			t.Fatalf("the daemon was asked %d times, want once by the agent and at once again by the launcher", asked)
		}
		a.mayStart()
		a.wantOneStart("Do it.", canStart)
	})
}

func TestTheLauncherAsksWhenTheReportHasItsAnswerAndNotBefore(t *testing.T) {
	t.Parallel()
	for name, earlier := range map[string]bool{"the report came before the question": false, "the question was open before the report": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a := newAsking(t)
				var answered time.Time
				saves := func(turn *agentruntest.Turn) agentruntest.Outcome {
					a.save(report())
					return a.asks(turn)
				}
				a.turns["Report it."] = saves
				prompts := []string{"Do it."}
				if earlier {
					a.mustWait()
					a.turns["Report it."] = func(*agentruntest.Turn) agentruntest.Outcome {
						a.save(report())
						return agentruntest.Outcome{}
					}
					a.daemon.dispatchAway(true)
					a.turn("m2", "Report it.").next()
					prompts = append(prompts, "Report it.")
				} else {
					a.daemon.dispatchAway(true)
					a.turns["Do it."] = saves
					a.mustWait()
				}
				pass(time.Second)
				asked := len(a.daemon.asked())
				a.mayStart()
				pass(time.Hour)
				if len(a.daemon.asked()) != asked {
					t.Fatalf("the launcher asked %d times while a report had no answer", len(a.daemon.asked())-asked)
				}
				wantPrompts(t, a.rig, prompts...)
				a.daemon.set(func(d *daemon) {
					d.noReport = false
					d.onReport = func() { answered = time.Now() }
				})
				a.wantOneStart(append(prompts, canStart)...)
				if first := a.daemon.asked()[asked]; !first.Equal(answered) {
					t.Errorf("the launcher asked %s after the answer to the report, want at once", first.Sub(answered))
				}
			})
		})
	}
}

func TestAMayStartFromBeforeAReportStartsNoTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ away, itself bool }{
		"the report has no answer yet":      {away: true},
		"the report has its answer at once": {},
		"the command itself got the answer": {away: true, itself: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a := startAsking(t)
				a.turns["Report it."] = func(*agentruntest.Turn) agentruntest.Outcome {
					key := a.save(report())
					if tc.itself {
						a.answers(key)
					}
					return agentruntest.Outcome{}
				}
				a.daemon.dispatchAway(tc.away)
				a.daemon.set(func(d *daemon) { d.askTakes = 10 * time.Second })
				a.mayStart()
				pass(35 * time.Second)
				asked := len(a.daemon.asked())
				a.turn("m2", "Report it.").next()
				pass(time.Second)
				if a.running() != "" || asked != 2 {
					t.Fatalf("the turn %q runs, and the launcher asked %d times, want a turn that ended during its first question", a.running(), asked-1)
				}
				if tc.away && !tc.itself {
					pass(time.Hour)
					if again := len(a.daemon.asked()) - asked; again != 0 {
						t.Errorf("the launcher asked %d times more while the report had no answer", again)
					}
				} else {
					pass(8 * time.Second)
				}
				wantPrompts(t, a.rig, "Do it.", "Report it.")
				a.daemon.dispatchAway(false)
				a.wantOneStart("Do it.", "Report it.", canStart)
			})
		})
	}
}

func TestTheLauncherAsksSoonWhenTheCommandItselfGotTheAnswerToTheReport(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		open, answered, sending time.Duration
		asks                    bool
	}{
		"an hour after the report":                                     {answered: time.Hour},
		"in the turn of the report":                                    {open: 20 * time.Minute},
		"soon after a report that the agent's own question waits for":  {answered: 10 * time.Second, asks: true},
		"soon after a report that came when the launcher asked seldom": {open: 20 * time.Minute, answered: 10 * time.Second},
		"while the launcher's own try waits for the daemon":            {answered: 10 * time.Second, sending: 25 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a := startAsking(t)
				pass(tc.open)
				var key string
				a.turns["Report it."] = func(turn *agentruntest.Turn) agentruntest.Outcome {
					key = a.save(report())
					if tc.answered == 0 {
						a.answers(key)
					}
					if tc.asks {
						return a.asks(turn)
					}
					return agentruntest.Outcome{}
				}
				a.daemon.dispatchAway(true)
				a.daemon.set(func(d *daemon) { d.sendTakes = tc.sending })
				a.mayStart()
				asked := len(a.daemon.asked())
				a.turn("m2", "Report it.").next()
				if tc.answered > 0 {
					pass(tc.answered)
					wantPrompts(t, a.rig, "Do it.", "Report it.")
					if early := len(a.daemon.asked()) - asked; early != 0 {
						t.Fatalf("the launcher asked %d times while the report had no answer", early)
					}
					a.answers(key)
				}
				pass(6 * time.Second)
				if again := len(a.daemon.asked()) - asked; again == 0 {
					t.Fatal("the report has its answer, and after 6 seconds the launcher did not ask for the task")
				}
				a.wantOneStart("Do it.", "Report it.", canStart)
			})
		})
	}
}

func TestATaskThatCanStartWaitsForTheTurnThatRuns(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		late, own bool
		lasts     time.Duration
	}{
		"the task can start during the turn":                               {},
		"the answer comes during a short turn":                             {late: true, lasts: 10 * time.Second},
		"the agent starts it itself in that turn":                          {own: true},
		"the turn begins before the answer":                                {late: true},
		"the turn begins before the answer, and the agent starts it there": {late: true, own: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a := startAsking(t)
				finish := make(chan struct{})
				a.turns["The long one."] = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Until(finish)
					if tc.own {
						return a.asks(turn)
					}
					return agentruntest.Outcome{}
				}
				if tc.late {
					a.daemon.set(func(d *daemon) { d.askTakes = 10 * time.Second })
					pass(35 * time.Second)
				}
				a.mayStart()
				asked := len(a.daemon.asked())
				a.turn("m2", "The long one.").next()
				pass(cmp.Or(tc.lasts, time.Hour))
				if len(a.daemon.asked()) != asked {
					t.Fatalf("the launcher asked %d times while a turn ran", len(a.daemon.asked())-asked)
				}
				wantPrompts(t, a.rig, "Do it.", "The long one.")
				close(finish)
				if tc.own {
					a.wantOneStart("Do it.", "The long one.")
					return
				}
				pass(11 * time.Second)
				wantPrompts(t, a.rig, "Do it.", "The long one.", canStart)
				a.daemon.set(func(d *daemon) { d.askTakes = 0 })
				a.wantOneStart("Do it.", "The long one.", canStart)
			})
		})
	}
}

func TestAfterAPersonsStopNoTaskStartsBeforeTheNextTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := startAsking(t)
		a.turns["The long one."] = (*agentruntest.Turn).Hold
		a.turn("m2", "The long one.").next()
		wantStop(t, a.stopTurn(a.running()).next(), launcherwire.StopOutcomeStopped)
		a.mayStart()
		a.daemon.orders().Connected()
		pass(time.Hour)
		wantPrompts(t, a.rig, "Do it.", "The long one.")
		a.turn("m3", "Go on.").next()
		a.wantOneStart("Do it.", "The long one.", "Go on.", canStart)
	})
}

func TestAnOpenQuestionOutlivesTheLauncher(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := startAsking(t)
		a.dies()
		a.mayStart()
		a.wantOneStart("Do it.", canStart)
		a.dies()
		a.wantOneStart("Do it.", canStart)
	})
}

func TestALauncherThatDiesInTheTurnForTheTaskStartsNoSecondOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := startAsking(t)
		a.turns[canStart] = (*agentruntest.Turn).Hold
		a.mayStart()
		pass(time.Minute)
		wantPrompts(t, a.rig, "Do it.", canStart)
		a.dies()
		pass(time.Hour)
		if got := a.prompts(); len(got) != 3 || slices.Contains(got[2:], canStart) {
			t.Fatalf("the program got the prompts %q, want the one turn for the task, and then the word that it was interrupted", got)
		}
	})
}

func TestAnOpenQuestionEndsWithTheRun(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(*asking){
		"the agent is ended": func(a *asking) {
			if err := a.end(); err != nil {
				a.t.Fatal(err)
			}
		},
		"its program ends": func(a *asking) { a.crash() },
		"the agent is ended while it asks": func(a *asking) {
			a.daemon.set(func(d *daemon) { d.askTakes = 10 * time.Second })
			a.asksWithoutAnAnswer()
			synctest.Wait()
			if err := a.end(); err != nil {
				a.t.Fatal(err)
			}
			a.daemon.set(func(d *daemon) { d.askTakes = 0 })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a := startAsking(t)
				ends(a)
				asked := len(a.daemon.asked())
				a.mayStart()
				a.launch()
				pass(time.Hour)
				wantPrompts(t, a.rig, "Do it.")
				if len(a.daemon.asked()) != asked || a.daemon.last().WantsTask {
					t.Fatalf("the next run asked %d times, and its state is %+v, want no question", len(a.daemon.asked())-asked, a.daemon.last())
				}
			})
		})
	}
}

func TestATurnForATaskThatTheAgentDoesNotStartComesOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := startAsking(t)
		delete(a.turns, canStart)
		a.mayStart()
		pass(3 * time.Hour)
		wantPrompts(t, a.rig, "Do it.", canStart)
		if a.starts != 0 || a.daemon.last().WantsTask {
			t.Fatalf("the agent started %d times, and the state is %+v, want no start and no open question", a.starts, a.daemon.last())
		}
	})
}

func TestTheNewTryOfAFailedTurnComesBeforeTheTask(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newAsking(t)
		a.turns["Do it."] = func(turn *agentruntest.Turn) agentruntest.Outcome {
			a.asks(turn)
			return agentruntest.Overloaded()
		}
		a.mustWait()
		a.mayStart()
		a.daemon.orders().Connected()
		synctest.Wait()
		wantPrompts(t, a.rig, "Do it.")
		a.wantOneStart("Do it.", "529", canStart)
	})
}

func TestTheNewTryOfTheTurnForTheTaskSaysThatTheTaskCanStart(t *testing.T) {
	t.Parallel()
	fails := func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() }
	for name, tc := range map[string]struct {
		refuses int
		plays   func(a *asking) func(*agentruntest.Turn) agentruntest.Outcome
		message bool
		want    []string
	}{
		"the program does not take it":            {refuses: 1, want: []string{"This is a new try.\n\n" + canStart}},
		"the program does not take it twice":      {refuses: 2, want: []string{"This is a new try.\n\n" + canStart, "This is a new try.\n\n" + canStart}},
		"the model fails before the agent asks":   {plays: func(*asking) func(*agentruntest.Turn) agentruntest.Outcome { return fails }, want: []string{"This is a new try.\n\n" + canStart}},
		"a person's message comes before the try": {refuses: 1, message: true, want: []string{"Go on.", canStart}},
		"the model fails after the agent's own ask": {plays: func(a *asking) func(*agentruntest.Turn) agentruntest.Outcome {
			return func(turn *agentruntest.Turn) agentruntest.Outcome { a.asks(turn); return fails(turn) }
		}, want: []string{"This is a new try.\n\nGo on with your work where it stopped."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a := newAsking(t)
				play, left := a.agent.Play, tc.refuses
				a.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if strings.Contains(turn.Text(), "new try") && strings.Contains(turn.Text(), canStart) {
						turn.Show()
						return a.asks(turn)
					}
					return play(turn)
				}
				a.agent.Refuse = func(prompt string) *acp.RequestError {
					if left == 0 || !strings.Contains(prompt, canStart) {
						return nil
					}
					left--
					return agentruntest.Overloaded().Error
				}
				if tc.plays != nil {
					a.turns[canStart] = tc.plays(a)
				}
				a.mustWait()
				a.mayStart()
				a.daemon.orders().Connected()
				synctest.Wait()
				wantPrompts(t, a.rig, "Do it.", canStart)
				if tc.message {
					a.turn("m2", "Go on.").next()
				}
				a.wantOneStart(append([]string{"Do it.", canStart}, tc.want...)...)
			})
		})
	}
}

func TestTheTurnForTheTaskThatAlwaysFailsEndsWithTheTries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newAsking(t)
		a.agent.Refuse = func(prompt string) *acp.RequestError {
			if !strings.Contains(prompt, canStart) {
				return nil
			}
			return agentruntest.Overloaded().Error
		}
		a.mustWait()
		a.mayStart()
		pass(7 * 24 * time.Hour)
		if got, want := len(a.prompts()), 2+a.settings.NewTries; got != want || a.settings.NewTries == 0 || a.daemon.last().WantsTask {
			t.Fatalf("in a week the program got %d prompts, and the state is %+v, want %d: its turn, the turn for the task, and %d new tries", got, a.daemon.last(), want, a.settings.NewTries)
		}
	})
}

func TestTheLauncherAsksSoonForACommandThatAskedOutsideATurn(t *testing.T) {
	t.Parallel()
	for name, reports := range map[string]bool{"its report is on the way": true, "no report is on the way": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a := startAsking(t)
				pass(20 * time.Minute)
				a.daemon.dispatchAway(true)
				key, soon := "", 31*time.Second
				if reports {
					key, soon = a.save(report()), 6*time.Second
				}
				if answer, waits := a.startTask().(launcherwire.MustWait); !waits {
					t.Fatalf("got the answer %+v, want wait", answer)
				}
				a.mayStart()
				if reports {
					pass(10 * time.Second)
					a.answers(key)
				}
				asked := len(a.daemon.asked())
				pass(soon)
				if len(a.daemon.asked()) == asked {
					t.Fatalf("after %s the launcher did not ask for the task", soon)
				}
				a.wantOneStart("Do it.", canStart)
			})
		})
	}
}

func TestTheWordOfARefusedReportComesBeforeTheTask(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		asksAfter bool
		sending   time.Duration
	}{
		"the agent asked before the report":               {},
		"the agent asks after the report":                 {asksAfter: true},
		"the answer to the report takes 10 seconds":       {sending: 10 * time.Second},
		"the agent asks, and the answer takes 10 seconds": {asksAfter: true, sending: 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a, prompts := newAsking(t), []string{"Report it.", "the task was replaced", canStart}
				a.turns["Report it."] = func(turn *agentruntest.Turn) agentruntest.Outcome {
					a.save(report())
					if tc.asksAfter {
						return a.asks(turn)
					}
					return agentruntest.Outcome{}
				}
				if tc.asksAfter {
					a.launch()
				} else {
					a.mustWait()
					prompts = append([]string{"Do it."}, prompts...)
				}
				a.daemon.set(func(d *daemon) { d.refusal, d.sendTakes = replaced, tc.sending })
				a.mayStart()
				asked := len(a.daemon.asked())
				a.turn("m2", "Report it.").next()
				a.wantOneStart(prompts...)
				if after := len(a.daemon.asked()) - asked; after != 2 {
					t.Errorf("the daemon was asked %d times after the report, want once by the launcher when the refusal was told and once by the agent", after)
				}
			})
		})
	}
}

func TestATurnThatTheJournalCannotTakeComesWhenTheDiskIsBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := startAsking(t)
		back := a.journalAway()
		defer back()
		a.mayStart()
		pass(time.Hour)
		wantPrompts(t, a.rig, "Do it.")
		if !a.daemon.last().WantsTask {
			t.Fatal("the turn did not start, and the question is no longer open")
		}
		back()
		a.wantOneStart("Do it.", canStart)
	})
}

func TestAMayStartThatDidNotReachTheAgentComesAgainAsATurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newAsking(t)
		a.turns["Do it."] = func(*agentruntest.Turn) agentruntest.Outcome {
			a.asksWithoutAnAnswer()
			return agentruntest.Outcome{}
		}
		a.mayStart()
		a.launch()
		a.turn("m1", "Do it.").next()
		a.wantOneStart("Do it.", canStart)
	})
}
