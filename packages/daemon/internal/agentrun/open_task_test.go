package agentrun_test

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const (
	asksReport = "your task `build` of LEG-7 is still open"
	asksStart  = "A task of yours waits, and you have not started it. Run `dispatch task start`"
)

type step func() agentruntest.Outcome

func does(act func()) step {
	return func() agentruntest.Outcome { act(); return agentruntest.Outcome{} }
}

// worker gives the rig of an agent that is asked about its task. It does one step in each turn, and nothing in the
// turns after the last step.
func worker(t *testing.T, steps ...step) *rig {
	t.Helper()
	r := newRig(t)
	r.settings.Agent.Role = "implementer"
	r.does(steps...)
	return r
}

func (r *rig) does(steps ...step) {
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if len(steps) == 0 {
			return agentruntest.Outcome{}
		}
		now := steps[0]
		steps = steps[1:]
		return now()
	}
}

func (r *rig) says(message string) {
	r.t.Helper()
	r.turn(message, "Do "+message+".").next()
	pass(time.Minute)
}

func waitUntil(launch journal.Launch, at time.Time) launcherwire.SavedWait {
	saved := wait()
	saved.Attempt, saved.Launch = launch.Attempt, launch.Number
	saved.Body = fmt.Sprintf(`{"task_wait":{"waiting_on":"CI","wake_at":%q}}`, at.UTC().Format(time.RFC3339))
	return saved
}

func wantSilent(t *testing.T, r *rig, want ...journal.Launch) {
	t.Helper()
	var got []journal.Launch
	for _, end := range r.daemon.ends() {
		if end.Silent != nil {
			got = append(got, *end.Silent)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the daemon heard that the agent is silent about %+v, want %+v", got, want)
	}
}

func TestAWorkerIsAskedOnceAboutATaskThatItLeavesOpen(t *testing.T) {
	t.Parallel()
	second := firstLaunch
	second.Number = 2
	for name, tc := range map[string]struct {
		turn  func(r *rig) agentruntest.Outcome
		asked bool
	}{
		"it says nothing":   {func(r *rig) agentruntest.Outcome { return agentruntest.Outcome{} }, true},
		"it saved a report": {func(r *rig) agentruntest.Outcome { r.save(report()); return agentruntest.Outcome{} }, false},
		"Dispatch has not answered its saved report": {func(r *rig) agentruntest.Outcome {
			r.daemon.dispatchAway(true)
			r.save(report())
			return agentruntest.Outcome{}
		}, false},
		"it declared a wait": {func(r *rig) agentruntest.Outcome {
			r.save(waitUntil(firstLaunch, time.Now().Add(time.Hour)))
			return agentruntest.Outcome{}
		}, false},
		"the time of its wait is over": {func(r *rig) agentruntest.Outcome {
			r.save(waitUntil(firstLaunch, time.Now()))
			return agentruntest.Outcome{}
		}, true},
		"its later wait is over": {func(r *rig) agentruntest.Outcome {
			r.save(waitUntil(firstLaunch, time.Now().Add(time.Hour)))
			time.Sleep(time.Second)
			r.save(waitUntil(firstLaunch, time.Now()))
			return agentruntest.Outcome{}
		}, true},
		"its wait is of another launch": {func(r *rig) agentruntest.Outcome {
			r.save(waitUntil(second, time.Now().Add(time.Hour)))
			return agentruntest.Outcome{}
		}, true},
		"its wait has no answer yet": {func(r *rig) agentruntest.Outcome {
			r.daemon.dispatchAway(true)
			r.save(waitUntil(firstLaunch, time.Now().Add(time.Hour)))
			return agentruntest.Outcome{}
		}, false},
		"the model had no more tokens": {func(r *rig) agentruntest.Outcome { return agentruntest.Outcome{Stop: acp.StopReasonMaxTokens} }, true},
		"it did the most requests of a turn": {func(r *rig) agentruntest.Outcome {
			return agentruntest.Outcome{Stop: acp.StopReasonMaxTurnRequests}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				r = worker(t, func() agentruntest.Outcome { r.startTask(firstLaunch); return tc.turn(r) })
				r.daemon.receipt = accepted
				r.launch()
				r.turn("m1", "Do m1.").next()
				if name == "it says nothing" {
					synctest.Wait()
					wantPrompts(t, r, "Do m1.", asksReport)
				}
				pass(time.Minute)
				if !tc.asked {
					wantPrompts(t, r, "Do m1.")
					wantSilent(t, r)
					return
				}
				wantPrompts(t, r, "Do m1.", asksReport)
				wantSilent(t, r, firstLaunch)
				r.says("m2")
				wantPrompts(t, r, "Do m1.", asksReport, "Do m2.")
				wantSilent(t, r, firstLaunch, firstLaunch)
				r.says("m3")
				wantPrompts(t, r, "Do m1.", asksReport, "Do m2.", "Do m3.")
			})
		})
	}
}

// A command that the program answers itself, such as /context, asks the model nothing, so it is no turn that the worker
// ends of itself: nobody asks it about the task that it has, whose wait a turn before it declared.
func TestACommandThatAsksTheModelNothingAsksNothingAboutTheTask(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var r *rig
		r = worker(t, does(func() { r.startTask(firstLaunch); r.save(waitUntil(firstLaunch, time.Now().Add(time.Hour))) }))
		r.agent.Commands, r.agent.Local = []string{"context"}, []string{"context"}
		r.daemon.receipt = accepted
		r.launch()
		r.says("m1")
		wantPrompts(t, r, "Do m1.")
		r.turn("m2", "/context").next()
		pass(time.Minute)
		wantPrompts(t, r, "Do m1.", "/context")
		wantSilent(t, r)
	})
}

func TestAWorkerThatAnswersTheQuestionIsNotSilent(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(r *rig){
		"with a report": func(r *rig) { r.save(report()) },
		"with a wait, and then with a report": func(r *rig) {
			r.save(waitUntil(firstLaunch, time.Now().Add(time.Hour)))
			time.Sleep(time.Second)
			r.save(report())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				r = worker(t, does(func() { r.startTask(firstLaunch) }), does(func() { answer(r) }))
				r.daemon.receipt = accepted
				r.launch()
				r.says("m1")
				r.says("m2")
				wantPrompts(t, r, "Do m1.", asksReport, "Do m2.")
				wantSilent(t, r)
			})
		})
	}
}

// A worker waits for a check, another agent writes to it, it answers and ends its turn. That turn ended its wait in
// Dispatch, so nobody would wake the worker when nobody asked it.
func TestAWorkerIsAskedAgainOnlyAfterANewWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var r *rig
		waits := func() { r.save(waitUntil(firstLaunch, time.Now().Add(time.Hour))) }
		r = worker(t, does(func() { r.startTask(firstLaunch); waits() }), does(func() {}), does(waits), does(func() {}), does(waits))
		r.launch()
		r.says("m1")
		wantPrompts(t, r, "Do m1.")
		if got := len(r.daemon.ends()); got != 1 {
			t.Fatalf("the worker recorded %d turns before any other message, want only the turn that declared the wait", got)
		}
		r.says("m2")
		wantPrompts(t, r, "Do m1.", "Do m2.", asksReport)
		r.says("m3")
		wantPrompts(t, r, "Do m1.", "Do m2.", asksReport, "Do m3.", asksReport)
		wantSilent(t, r)
	})
}

// A refused wait comes back to the worker in a turn of its own, so the question waits for what the worker does then.
func TestAWorkerHearsOfItsRefusedWaitBeforeItIsAsked(t *testing.T) {
	t.Parallel()
	refuses := func(launcherwire.SavedWait) (int, string, error) { return 409, `{"code":"WAIT_REFUSED"}`, nil }
	const refused = "Dispatch refused a wait that you declared"
	for name, tc := range map[string]struct {
		waitsIn int // The turn that declares the wait.
		late    bool
		want    []string
	}{
		"before the end of its turn": {1, false, []string{"Do m1.", refused, asksReport, "Do m2."}},
		"after the end of its turn":  {1, true, []string{"Do m1.", refused, asksReport, "Do m2."}},
		"after the question":         {2, false, []string{"Do m1.", asksReport, refused, "Do m2."}},
		"long after the question":    {2, true, []string{"Do m1.", asksReport, refused, "Do m2."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				step := func(number int) step {
					return does(func() {
						if number == 1 {
							r.startTask(firstLaunch)
						}
						if number == tc.waitsIn {
							r.save(waitUntil(firstLaunch, time.Now().Add(10*time.Hour)))
							time.Sleep(3 * time.Minute)
						}
					})
				}
				r = worker(t, step(1), step(2))
				r.daemon.answerWait = refuses
				r.daemon.dispatchAway(tc.late)
				r.launch()
				r.turn("m1", "Do m1.").next()
				pass(time.Hour)
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				r.says("m2")
				wantPrompts(t, r, tc.want...)
				wantSilent(t, r, firstLaunch, firstLaunch)
			})
		})
	}
}

func TestAWaitThatTheNextTurnEndedBringsNoPromptAfterTheQuestion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var r *rig
		r = worker(t, does(func() { r.startTask(firstLaunch); r.save(waitUntil(firstLaunch, time.Now().Add(10*time.Hour))) }))
		r.daemon.answerWait = func(launcherwire.SavedWait) (int, string, error) { return 409, `{"code":"WAIT_REFUSED"}`, nil }
		r.daemon.dispatchAway(true)
		r.launch()
		r.says("m1")
		r.says("m2")
		wantPrompts(t, r, "Do m1.", "Do m2.", asksReport)
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		wantPrompts(t, r, "Do m1.", "Do m2.", asksReport)
	})
}

func closedOver(r *rig, works func()) {
	r.launch()
	r.turn("m1", "Do m1.").next()
	closeAdmission(r.t, r)
	pass(time.Minute)
	works()
	pass(time.Minute)
	r.crash()
}

func TestAQuestionThatNoRunCouldAskIsAskedByTheNextOne(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(r *rig){
		"the disk refused the turn of the question": func(r *rig) {
			state := filepath.Join(r.settings.Journal, "state.json")
			back := func() {}
			r.watch = func() {
				if data, err := os.ReadFile(state); err == nil && strings.Contains(string(data), "task-open/") {
					back = r.journalAway()
				}
			}
			r.launch()
			r.says("m1")
			r.crash()
			r.watch = nil
			back()
		},
		"the disk took the end of the turn only after the program ended": func(r *rig) {
			r.launch()
			r.turn("m1", "Do m1.").next()
			back := r.journalAway()
			pass(2 * time.Second)
			time.AfterFunc(time.Second, back)
			r.crash()
		},
		"the program worked by itself while turn admission was closed": func(r *rig) {
			closedOver(r, func() {
				r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} })
			})
		},
		"a person stopped a turn of the program while turn admission was closed": func(r *rig) {
			closedOver(r, func() {
				go r.agent.Work((*agentruntest.Turn).Hold)
				pass(time.Minute)
				r.stopTurn(r.running()).next()
			})
		},
		"the program ended before a person's stop ended its own turn, while turn admission was closed": func(r *rig) {
			closedOver(r, func() {
				go r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { time.Sleep(time.Hour); return agentruntest.Outcome{} })
				pass(time.Minute)
				r.stopTurn(r.running())
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				r = worker(t, does(func() { r.startTask(firstLaunch); time.Sleep(time.Second) }), does(func() { r.startTask(firstLaunch); r.save(report()) }))
				r.daemon.receipt = accepted
				ends(r)
				wantPrompts(t, r, "Do m1.")
				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, "Do m1.", "Your last turn ended and left a task of yours open.")
				wantSilent(t, r)
			})
		})
	}
}

func TestAQuestionOfTheRunBeforeIsTheOnlyOne(t *testing.T) {
	t.Parallel()
	long := does(func() { time.Sleep(2 * time.Minute) })
	for name, tc := range map[string]struct {
		before func(r *rig)
		first  []string
		silent journal.Launch
	}{
		"about a launch that the agent did not start": {func(r *rig) {
			r.does(long)
			r.launch()
			r.view("write").hearsOf("d-1", waiting(journal.Launch{Issue: "LEG-9", Attempt: "b1", Number: 1}))
		}, []string{"A task waits for you."}, journal.Launch{Issue: "LEG-9", Attempt: "b1", Number: 1}},
		"about a task that nobody knows": {func(r *rig) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { turn.Show(); return turn.Hold() }
			r.launch()
			r.turn("m1", "Do m1.").next()
			r.crash()
			r.does(long)
			r.launch()
		}, []string{"Do m1.", again}, journal.Launch{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := worker(t)
				tc.before(r)
				synctest.Wait()
				closeAdmission(t, r)
				pass(time.Hour)
				wantPrompts(t, r, tc.first...)
				r.crash()
				r.launch()
				pass(time.Hour)
				r.says("m2")
				pass(time.Hour)
				wantPrompts(t, r, append(tc.first, "Your last turn ended and left a task of yours open.", "Do m2.")...)
				wantSilent(t, r, tc.silent)
			})
		})
	}
}

func TestATurnIsJudgedWhenItsFilesCanBeReadAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var r *rig
		r = worker(t, does(func() { r.startTask(firstLaunch); time.Sleep(time.Second) }), does(func() { r.save(report()) }))
		r.daemon.receipt = accepted
		r.launch()
		r.turn("m1", "Do m1.").next()
		back := r.journalAway()
		pass(time.Minute)
		reopen := r.hideSaved()
		back()
		pass(time.Hour)
		wantPrompts(t, r, "Do m1.")
		if err := reopen(); err != nil {
			t.Fatal(err)
		}
		pass(time.Hour)
		wantPrompts(t, r, "Do m1.", asksReport)
		wantSilent(t, r)
	})
}

func TestACompactionDoesNotEndAWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var r *rig
		r = worker(t, does(func() { r.startTask(firstLaunch); r.save(waitUntil(firstLaunch, time.Now().Add(time.Hour))) }))
		r.launch()
		r.says("m1")
		if got := <-r.compact(); got.err != nil {
			t.Fatalf("the compaction gave the error %v", got.err)
		}
		pass(time.Minute)
		if got := len(r.daemon.ends()); got != 2 {
			t.Fatalf("the daemon got %d ends, want the one of m1 and the one of the compaction", got)
		}
		wantSilent(t, r)
		for _, prompt := range r.prompts() {
			if strings.Contains(prompt, asksReport) {
				t.Fatalf("the worker is asked after the compaction: %q", prompt)
			}
		}
	})
}

func TestAWorkerIsAskedAboutTheJobThatItWaitsFor(t *testing.T) {
	t.Parallel()
	for name, declared := range map[string]bool{"without a wait": false, "with a wait": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.settings.Agent.Role = "implementer"
				r.does(does(func() {
					r.startTask(firstLaunch)
					r.jobsRun("One")
					if declared {
						own := waitUntil(firstLaunch, time.Now().Add(time.Hour))
						own.OwnJob = true
						r.save(own)
					}
				}))
				r.launch()
				r.says("m1")
				if declared {
					wantPrompts(t, r, "Do m1.")
					return
				}
				wantPrompts(t, r, "Do m1.", asksReport)
				if asked := r.prompts()[1]; !strings.Contains(asked, "\n- job One\n") || !strings.Contains(asked, "a wait for a job of your own") {
					t.Fatalf("the question %q does not name the job and the wait for it", asked)
				}
				wantSilent(t, r, firstLaunch)
			})
		})
	}
}

func TestTheReportOfTheStartedTaskIsKnownUntilTheNextStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var r *rig
		r = worker(t, does(func() { r.startTask(firstLaunch); r.save(report()) }))
		r.daemon.receipt = accepted
		r.launch()
		r.says("m1")
		r.says("m2")
		r.says("m3")
		wantPrompts(t, r, "Do m1.", "Do m2.", "Do m3.")
		wantSilent(t, r)
	})
}

func TestARefusalOfTheReportComesBeforeTheQuestion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var r *rig
		r = worker(t, does(func() { r.startTask(firstLaunch); r.save(report()) }))
		r.daemon.refusal = replaced
		r.launch()
		r.says("m1")
		pass(time.Hour)
		wantPrompts(t, r, "Do m1.", "the task was replaced", asksReport)
		wantSilent(t, r, firstLaunch)
	})
}

func waiting(launch journal.Launch) map[string]any {
	return map[string]any{legionacp.KeyActingFor: legionacp.ActorLegion,
		legionacp.KeyMessageKey: fmt.Sprintf("agent.s1.legion-task-waiting/%s/%s/%d/s1", launch.Issue, launch.Attempt, launch.Number)}
}

func (v *viewer) hearsOf(message string, meta map[string]any) {
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": acp.AgentMethodSessionPrompt, "params": written(v, message, "A task waits for you.", meta)})
	pass(time.Minute)
}

func TestAWorkerThatDoesNotStartTheTaskOfAMessageIsAskedOnce(t *testing.T) {
	t.Parallel()
	told := journal.Launch{Issue: "LEG-7", Attempt: "a1", Number: 1}
	from := func(actor string) map[string]any {
		meta := waiting(told)
		meta[legionacp.KeyActingFor] = actor
		return meta
	}
	for name, tc := range map[string]struct {
		meta  map[string]any
		turn  func(r *rig)
		asked bool
	}{
		"it does nothing":             {waiting(told), func(*rig) {}, true},
		"it starts it and reports":    {waiting(told), func(r *rig) { r.startTask(firstLaunch); r.save(report()) }, false},
		"a person wrote that message": {from(ana), func(*rig) {}, false},
		"another message":             {map[string]any{legionacp.KeyActingFor: legionacp.ActorLegion, legionacp.KeyMessageKey: "agent.s1.legion-news/LEG-7"}, func(*rig) {}, false},
		"the task was taken from it": {waiting(told), func(r *rig) {
			r.taskState(launcherwire.TaskFailed{Reason: "It was taken.", Issue: "LEG-7", TaskKey: "build", Attempt: "a1", Launch: 1, BindingID: "b1", TeamRun: "t1", Session: "s1", At: time.Now().UTC().Truncate(time.Millisecond)})
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				r = worker(t, does(func() { tc.turn(r) }))
				r.daemon.receipt = accepted
				r.launch()
				many := r.view("write")
				many.hearsOf("d-1", tc.meta)
				if !tc.asked {
					wantPrompts(t, r, "A task waits for you.")
					wantSilent(t, r)
					return
				}
				wantPrompts(t, r, "A task waits for you.", asksStart)
				wantSilent(t, r, told)
				r.says("m2")
				wantPrompts(t, r, "A task waits for you.", asksStart, "Do m2.")
				wantSilent(t, r, told)
			})
		})
	}
}

func TestATaskThatAWorkerHearsOfInAProgramThatDiesIsNotForgotten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		told := journal.Launch{Issue: "LEG-7", Attempt: "a1", Number: 1}
		r, died := keeper(t, agentruntest.Outcome{}, 1)
		many := r.view("write")
		promptedTurn(r)
		var got legionacp.SteeringResult
		many.call(&got, legionacp.MethodSteering, written(many, "d-1", "A task waits for you.", waiting(told)))
		if got.Outcome != legionacp.OutcomeInjected {
			t.Fatalf("the message got %+v, want it in the turn", got)
		}
		pass(3 * time.Second)
		died()
		r.settings.Agent.Role = "implementer"
		r.dies()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "A task waits for you.", asksStart)
		wantSilent(t, r, told)
	})
}

func TestATaskThatAWorkerHearsOfDuringAnotherOneIsNotForgotten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const notice = "A task waits for you."
		next := journal.Launch{Issue: "LEG-7", Attempt: "a2", Number: 1}
		var r *rig
		finish := make(chan struct{})
		r = worker(t, does(func() { r.startTask(firstLaunch); <-finish; r.save(report()) }),
			does(func() {
				r.startTask(journal.Launch{Issue: "LEG-7", Task: "check", Attempt: "a2", Number: 1, BindingID: "b2"})
			}))
		r.agent.Steering = true
		r.daemon.receipt = accepted
		r.launch()
		many := r.view("write")
		r.turn("m1", "Do m1.").next()
		synctest.Wait()
		many.asked++
		many.send(map[string]any{"id": many.asked, "method": legionacp.MethodSteering, "params": written(many, "d-1", notice, waiting(next))})
		synctest.Wait()

		var steered []string
		for _, request := range r.agent.Requests() {
			if request.Method == legionacp.MethodSteering {
				steered = append(steered, request.Text())
			}
		}
		wantPrompts(t, r, "Do m1.")
		if !slices.Equal(steered, []string{notice}) {
			t.Errorf("the adapter got %q while its turn was running, want the task notice once", steered)
		}
		many.ended(fmt.Sprint(many.asked), `{"outcome":"injected"}`)
		close(finish)

		pass(time.Minute)
		wantPrompts(t, r, "Do m1.", asksStart)
		next.Task, next.BindingID = "check", "b2"
		wantSilent(t, r, next)
		ends := r.daemon.ends()
		if len(ends) != 2 || len(ends[1].Launches) != 1 || ends[1].Launches[0].BindingID != "b2" {
			t.Fatalf("the daemon recorded %+v, want the second turn to start only the launch with binding b2", ends)
		}
	})
}

func TestOnlyTheNewestLaunchOfAnAttemptIsAskedAbout(t *testing.T) {
	t.Parallel()
	first, next := journal.Launch{Issue: "LEG-7", Attempt: "a1", Number: 1}, journal.Launch{Issue: "LEG-7", Attempt: "a1", Number: 2}
	other := journal.Launch{Issue: "LEG-9", Attempt: "b1", Number: 1}
	for name, tc := range map[string]struct {
		started bool
		heard   []journal.Launch
		then    []string // The question after the next turn.
		silent  []journal.Launch
	}{
		"it started the one before":      {true, []journal.Launch{next}, nil, nil},
		"it heard of the one before":     {false, []journal.Launch{first, next}, nil, nil},
		"the older message comes late":   {false, []journal.Launch{next, first}, nil, nil},
		"a launch of another task waits": {false, []journal.Launch{next, other}, []string{asksStart}, []journal.Launch{other}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				heard := make(chan struct{})
				r := worker(t, does(func() { <-heard }))
				r.agent.Steering = true
				r.launch()
				many := r.view("write")
				r.turn("m1", "Do m1.").next()
				pass(time.Second)
				if tc.started {
					r.startTask(firstLaunch)
				}
				for i, launch := range tc.heard {
					var got legionacp.SteeringResult
					many.call(&got, legionacp.MethodSteering, written(many, fmt.Sprintf("d-%d", i), "A task waits for you.", waiting(launch)))
					if got.Outcome != legionacp.OutcomeInjected {
						t.Fatalf("the message got %+v, want it in the turn", got)
					}
				}
				close(heard)
				pass(time.Minute)
				wantPrompts(t, r, "Do m1.", asksStart)
				wantSilent(t, r, next)
				r.says("m2")
				wantPrompts(t, r, append([]string{"Do m1.", asksStart, "Do m2."}, tc.then...)...)
				wantSilent(t, r, append([]journal.Launch{next}, tc.silent...)...)
			})
		})
	}
}

func TestATaskThatAWorkerHearsOfAtTheVeryEndOfItsTurnIsNotForgotten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		told := journal.Launch{Issue: "LEG-7", Attempt: "a1", Number: 1}
		r := worker(t)
		turns, over := make(chan *agentruntest.Turn, 1), make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do m1." {
				turns <- turn
				<-over
			}
			return agentruntest.Outcome{}
		}
		r.agent.Steering = true
		r.agent.Steered = func(message string) string {
			(<-turns).ShowSteered(message)
			close(over)
			time.Sleep(time.Minute)
			return legionacp.OutcomeInjected
		}
		r.launch()
		many := r.view("write")
		r.turn("m1", "Do m1.").next()
		pass(time.Second)
		many.asked++
		many.send(map[string]any{"id": many.asked, "method": legionacp.MethodSteering, "params": written(many, "d-1", "A task waits for you.", waiting(told))})
		pass(time.Hour)
		wantPrompts(t, r, "Do m1.", asksStart)
		wantSilent(t, r, told)
	})
}

// The daemon says that a launch waits for the worker once Envoy took its notice, which the worker's own Envoy plugin can
// give it past the runner. The runner asks about that launch as it asks about one whose notice it gave the worker itself:
// once, after a turn that the worker ends by itself without its start, and the next such turn names it as silent.
func TestAWorkerIsAskedOnceAboutATaskThatTheDaemonSaysWaits(t *testing.T) {
	t.Parallel()
	next := journal.Launch{Issue: "LEG-7", Task: "check", Attempt: "a2", Number: 1, BindingID: "b2"}
	startsNext := func(r *rig) {
		r.startTask(next)
		done := report()
		done.Attempt, done.BindingID = next.Attempt, next.BindingID
		r.save(done)
	}
	for name, tc := range map[string]struct {
		idle    bool
		session string
		turn    func(r *rig)
		asked   bool
	}{
		"it ends its turn without a start": {turn: func(r *rig) { r.save(report()) }, asked: true},
		"it starts it in that turn":        {turn: func(r *rig) { r.save(report()); startsNext(r) }},
		"a wait of its own task is open": {turn: func(r *rig) {
			r.save(waitUntil(firstLaunch, time.Now().Add(time.Hour)))
		}},
		"it hears of it between turns and starts it": {idle: true, turn: startsNext},
		"the word names another session":             {session: "another", turn: func(r *rig) { r.save(report()) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				told := make(chan struct{})
				steps := []step{does(func() { r.startTask(firstLaunch); <-told; tc.turn(r) })}
				if tc.idle {
					steps = []step{does(func() { r.startTask(firstLaunch); r.save(report()) }), does(func() { tc.turn(r) })}
				}
				r = worker(t, steps...)
				r.daemon.receipt = accepted
				r.launch()
				r.turn("m1", "Do m1.").next()
				if tc.idle {
					pass(time.Minute)
				} else {
					synctest.Wait()
				}
				err := r.daemon.orders().TaskWaits(cmp.Or(tc.session, r.opened), next)
				if wantErr := tc.session != ""; (err != nil) != wantErr || wantErr && !errors.Is(err, agentrun.ErrStale) {
					t.Errorf("the word that the task waits got %v, want ErrStale only for another session", err)
				}
				close(told)
				if tc.idle {
					r.says("m2")
					wantPrompts(t, r, "Do m1.", "Do m2.")
					wantSilent(t, r)
					return
				}
				pass(time.Minute)
				if !tc.asked {
					wantPrompts(t, r, "Do m1.")
					wantSilent(t, r)
					return
				}
				wantPrompts(t, r, "Do m1.", asksStart)
				wantSilent(t, r, next)
				r.says("m2")
				r.says("m3")
				wantPrompts(t, r, "Do m1.", asksStart, "Do m2.", "Do m3.")
				wantSilent(t, r, next)
			})
		})
	}
}

func TestAWorkerThatWasStartedAnewIsAskedOnceToStartItsTask(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		turn func(r *rig)
		want []string
		open []journal.Launch
	}{
		"it goes on without a start": {func(*rig) {}, []string{asksStart}, []journal.Launch{firstLaunch, firstLaunch}},
		"its start fails": {func(r *rig) {
			r.taskState(launcherwire.TaskFailed{Reason: "Dispatch did not answer.", Session: "s1", At: time.Now().UTC().Truncate(time.Millisecond)})
		}, []string{asksStart}, []journal.Launch{firstLaunch, firstLaunch}},
		"it starts and reports": {func(r *rig) { r.startTask(firstLaunch); r.save(report()) }, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := worker(t)
				r.daemon.receipt = accepted
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { turn.Show(); return turn.Hold() }
				r.launch()
				r.turn("m1", "Do m1.").next()
				r.startTask(firstLaunch)
				r.crash()
				r.does(does(func() {
					if _, err := os.Stat(filepath.Join(r.settings.Saved, launcherwire.TaskFile)); !os.IsNotExist(err) {
						t.Errorf("the agent has the task of its earlier start (%v)", err)
					}
					tc.turn(r)
				}))
				r.launch()
				pass(time.Hour)
				r.says("m2")
				wantPrompts(t, r, slices.Concat([]string{"Do m1.", again}, tc.want, []string{"Do m2."})...)
				wantSilent(t, r, tc.open...)
			})
		})
	}
}

// The worker asks for its task again, as it was told, and Dispatch has none. Then the command writes no file.
func TestAWorkerThatReportedBeforeItsInterruptedTurnIsNotAskedToStartATask(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var r *rig
		r = worker(t, does(func() { r.startTask(firstLaunch); r.save(report()) }))
		r.daemon.receipt = accepted
		r.launch()
		r.says("m1")
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { turn.Show(); return turn.Hold() }
		r.turn("m2", "Do m2.").next()
		r.crash()
		r.does()
		r.launch()
		pass(time.Hour)
		r.says("m3")
		wantPrompts(t, r, "Do m1.", "Do m2.", again, "Do m3.")
		wantSilent(t, r)
	})
}

func TestAWorkerIsAskedAboutTheTaskThatAnEarlierRunLeftOpen(t *testing.T) {
	t.Parallel()
	next, older := journal.Launch{Issue: "LEG-7", Attempt: "a1", Number: 2}, journal.Launch{Issue: "LEG-7", Attempt: "a1", Number: 1}
	second := firstLaunch
	second.Number, second.BindingID = 2, "b2"
	waits := func(r *rig) { r.save(waitUntil(firstLaunch, time.Now().Add(10*time.Hour))) }
	reports := func(r *rig) { r.save(report()) }
	startFails := func(r *rig) {
		r.taskState(launcherwire.TaskFailed{Reason: "Dispatch did not answer.", Session: "s1", At: time.Now().UTC().Truncate(time.Millisecond)})
	}
	nothing := func(*rig) agentruntest.Outcome { return agentruntest.Outcome{} }
	for name, tc := range map[string]struct {
		before func(r *rig)
		away   bool
		heard  *journal.Launch
		then   func(r *rig)
		asked  func(r *rig) agentruntest.Outcome
		want   []string
		open   []journal.Launch
	}{
		"it waited and says nothing": {before: waits, asked: nothing, want: []string{asksStart}, open: []journal.Launch{firstLaunch, firstLaunch, firstLaunch}},
		"it waited, and then starts again and reports": {before: waits, asked: func(r *rig) agentruntest.Outcome {
			r.startTask(firstLaunch)
			r.save(report())
			return agentruntest.Outcome{}
		}, want: []string{asksStart}},
		"it waited, and then starts again and says nothing": {before: waits, asked: func(r *rig) agentruntest.Outcome {
			r.startTask(firstLaunch)
			return agentruntest.Outcome{}
		}, want: []string{asksStart}, open: []journal.Launch{firstLaunch, firstLaunch, firstLaunch}},
		"it waited, and a person stops the question": {before: waits, asked: func(r *rig) agentruntest.Outcome {
			send(r, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: r.running()}, launcherwire.DecodeStopAnswer)
			time.Sleep(time.Second)
			return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
		}, want: []string{asksStart}, open: []journal.Launch{firstLaunch, firstLaunch}},
		"it waited and hears of the next launch": {before: waits, heard: &next, asked: nothing, want: []string{asksStart}, open: []journal.Launch{next}},
		"it hears late of the launch before": {before: func(r *rig) { r.startTask(second); r.save(waitUntil(second, time.Now().Add(10*time.Hour))) },
			heard: &older, asked: nothing, want: []string{asksStart}, open: []journal.Launch{second, second, second}},
		"it reported": {before: reports, asked: nothing},
		"it waited, and its next start fails": {before: waits, then: startFails, asked: nothing, want: []string{asksStart},
			open: []journal.Launch{firstLaunch, firstLaunch, firstLaunch}},
		"it reported, and its next start fails": {before: reports, then: startFails, asked: nothing, want: []string{asksStart}, open: []journal.Launch{{}}},
		"it reported, and nobody took it yet":   {before: reports, away: true, asked: nothing, want: []string{asksStart}, open: []journal.Launch{firstLaunch, firstLaunch, firstLaunch}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				r = worker(t, does(func() { r.startTask(firstLaunch); tc.before(r) }))
				r.daemon.receipt = accepted
				r.launch()
				r.daemon.dispatchAway(tc.away)
				r.says("m1")
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.daemon.dispatchAway(false)
				r.does(does(func() {
					if tc.then != nil {
						tc.then(r)
					}
				}), func() agentruntest.Outcome { return tc.asked(r) })
				r.launch()
				pass(time.Hour)
				then := "Do m2."
				if tc.heard != nil {
					then = "A task waits for you."
					r.view("write").hearsOf("d-1", waiting(*tc.heard))
				} else {
					r.says("m2")
				}
				r.says("m3")
				r.says("m4")
				wantPrompts(t, r, slices.Concat([]string{"Do m1.", then}, tc.want, []string{"Do m3.", "Do m4."})...)
				wantSilent(t, r, tc.open...)
			})
		})
	}
}

func TestAWorkerIsAskedOnlyAfterATurnThatShowsItsSilence(t *testing.T) {
	t.Parallel()
	second := firstLaunch
	second.Number, second.BindingID = 2, "b2"
	later := journal.Launch{Issue: "LEG-9", Task: "test", Attempt: "b1", Number: 1, BindingID: "c1"}
	nothing := does(func() {})
	waitsLong := func(r *rig) { r.save(waitUntil(firstLaunch, time.Now().Add(10*time.Hour))) }
	const line = "Your background subagent One ended."
	for name, play := range map[string]func(t *testing.T){
		"the next launch of the same attempt": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch) }), nothing, does(func() { r.startTask(second) }))
			r.launch()
			r.says("m1")
			r.says("m2")
			wantPrompts(t, r, "Do m1.", asksReport, "Do m2.", asksReport)
			wantSilent(t, r, firstLaunch, second)
		},
		"the same number of another attempt": func(t *testing.T) {
			next := firstLaunch
			next.Attempt, next.BindingID = "a2", "b9"
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch) }), nothing, does(func() { r.startTask(next) }))
			r.launch()
			r.says("m1")
			r.says("m2")
			wantPrompts(t, r, "Do m1.", asksReport, "Do m2.", asksReport)
			wantSilent(t, r, firstLaunch, next)
		},
		"a turn of the program ends the wait": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); waitsLong(r) }))
			r.daemon.receipt = accepted
			r.launch()
			r.says("m1")
			wantPrompts(t, r, "Do m1.")
			r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} })
			pass(time.Minute)
			wantPrompts(t, r, "Do m1.", asksReport)
		},
		"a turn of the program before the new try": func(t *testing.T) {
			var r *rig
			r = worker(t, func() agentruntest.Outcome { r.startTask(firstLaunch); return agentruntest.Overloaded() })
			r.launch()
			r.turn("m1", "Do m1.")
			synctest.Wait()
			r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} })
			synctest.Wait()
			wantPrompts(t, r, "Do m1.")
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.", "API Error: 529 Overloaded", asksReport)
		},
		"a person stops a turn that ends by itself": func(t *testing.T) {
			r := worker(t)
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				r.startTask(firstLaunch)
				<-turn.Done()
				return agentruntest.Outcome{}
			}
			r.launch()
			r.turn("m1", "Do m1.").next()
			pass(time.Second)
			r.stopTurn(r.running())
			pass(time.Minute)
			wantPrompts(t, r, "Do m1.")
			wantSilent(t, r)
		},
		"a wait of an earlier turn is not at Dispatch yet": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); waitsLong(r) }))
			r.daemon.dispatchAway(true)
			r.launch()
			r.says("m1")
			wantPrompts(t, r, "Do m1.")
			r.says("m2")
			wantPrompts(t, r, "Do m1.", "Do m2.", asksReport)
		},
		"the file of the task is broken for one turn": func(t *testing.T) {
			var r *rig
			file := func() string { return filepath.Join(r.settings.Saved, launcherwire.TaskFile) }
			r = worker(t, does(func() {
				if err := os.WriteFile(file(), []byte("{"), 0o600); err != nil {
					t.Error(err)
				}
			}), does(func() {
				if err := os.Remove(file()); err != nil {
					t.Error(err)
				}
			}))
			r.launch()
			r.view("write").hearsOf("d-1", waiting(later))
			wantPrompts(t, r, "A task waits for you.")
			r.says("m2")
			wantPrompts(t, r, "A task waits for you.", "Do m2.", asksStart)
		},
		"a wait and then a report while another launch waits": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); waitsLong(r); time.Sleep(time.Second); r.save(report()) }))
			r.daemon.receipt = accepted
			r.launch()
			r.view("write").hearsOf("d-1", waiting(later))
			wantPrompts(t, r, "A task waits for you.", asksStart)
		},
		"a refusal comes before the question about another launch": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() {
				r.daemon.set(func(d *daemon) { d.refusal = "The commit is not there." })
				r.startTask(firstLaunch)
				r.save(report())
				time.Sleep(3 * time.Minute) // The answer of Dispatch is there before this turn ends.
			}))
			r.launch()
			r.view("write").hearsOf("d-1", waiting(later))
			pass(time.Hour)
			wantPrompts(t, r, "A task waits for you.", "The commit is not there.", asksReport)
		},
		"a refusal that only the agent's command got": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() {
				r.startTask(firstLaunch)
				r.save(report())
				time.Sleep(3 * time.Minute)
			}))
			r.daemon.refusal = replaced
			r.daemon.onReport = func() { r.refusesInTheCommand(r.daemon.reports[0]) }
			r.launch()
			r.view("write").hearsOf("d-1", waiting(later))
			pass(time.Hour)
			wantPrompts(t, r, "A task waits for you.", asksReport)
			wantSilent(t, r, firstLaunch)
		},
		"a refusal that the launcher and then the agent's command got": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() {
				r.startTask(firstLaunch)
				key := r.save(report())
				time.Sleep(3 * time.Minute)
				r.refusesInTheCommand(key)
			}))
			r.daemon.refusal = replaced
			r.launch()
			r.view("write").hearsOf("d-1", waiting(later))
			pass(time.Hour)
			wantPrompts(t, r, "A task waits for you.", asksReport)
			wantSilent(t, r, firstLaunch)
		},
		"a lost job of a worker without a task": func(t *testing.T) {
			r := withJobs(t)
			r.settings.Agent.Role = "implementer"
			r.does(does(func() { r.jobsRun("One") }))
			r.launch()
			r.says("m1")
			wantPrompts(t, r, "Do m1.")
			r.crash()
			r.launch()
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.", "The program that runs you ended, and was started again.", asksStart)
		},
		"a failed turn of an earlier run of a worker without a task": func(t *testing.T) {
			r := worker(t, func() agentruntest.Outcome { return agentruntest.Overloaded() })
			r.launch()
			r.turn("m1", "Do m1.")
			synctest.Wait()
			r.crash()
			r.launch()
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.", "API Error: 529 Overloaded", asksStart)
		},
		"a note about a stopped job waits": func(t *testing.T) {
			r := withJobs(t)
			r.settings.Agent.Role = "implementer"
			r.does(func() agentruntest.Outcome {
				r.startTask(firstLaunch)
				time.Sleep(time.Second)
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			})
			r.launch()
			r.turn("m1", "Do m1.").next()
			r.stopTurn(r.running())
			r.sendJob(map[string]any{"id": "job:One", "name": "subagent One", "quiet": true})
			pass(time.Minute)
			wantHeld(t, r, "job:One")
			r.turn("m2", "/status").next()
			pass(time.Minute)
			wantPrompts(t, r, "Do m1.", "/status", asksReport)
		},
		"a result that the program does not confirm": func(t *testing.T) {
			r, s := scripted(t)
			r.settings.Agent.Role = "implementer"
			s.untold.Store(line)
			r.does(does(func() {
				r.startTask(firstLaunch)
				r.sendJob(map[string]any{"id": "job:One", "name": "subagent One", "untold": true})
				time.Sleep(time.Second)
			}))
			r.launch()
			r.says("m1")
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.", line, asksReport)
			wantSilent(t, r, firstLaunch)
		},
		"turn admission is closed until later": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); time.Sleep(time.Minute) }))
			r.launch()
			r.turn("m1", "Do m1.").next()
			closeAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.")
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, ResultWaiting: true, InputSinceClose: true})
			openAdmission(t, r)
			pass(time.Minute)
			wantPrompts(t, r, "Do m1.", asksReport)
			wantSilent(t, r, firstLaunch)
		},
		"the program reports by itself while turn admission is closed": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); time.Sleep(time.Minute) }))
			r.daemon.receipt = accepted
			r.launch()
			r.turn("m1", "Do m1.").next()
			closeAdmission(t, r)
			pass(time.Hour)
			r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { r.save(report()); return agentruntest.Outcome{} })
			pass(time.Hour)
			openAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.")
			wantSilent(t, r)
		},
		"the program reports in a turn of its own that fails while turn admission is closed": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); time.Sleep(time.Minute) }))
			r.daemon.receipt = accepted
			r.launch()
			r.turn("m1", "Do m1.").next()
			closeAdmission(t, r)
			pass(time.Hour)
			r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { r.save(report()); return agentruntest.Overloaded() })
			pass(time.Hour)
			openAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.")
			wantSilent(t, r)
			if r.daemon.orders().AdmissionStatus().ResultWaiting {
				t.Error("the question still waits for a turn, although the worker reported")
			}
		},
		"a job of the worker reports while turn admission is closed": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); time.Sleep(time.Minute) }))
			r.daemon.receipt = accepted
			r.launch()
			r.turn("m1", "Do m1.").next()
			closeAdmission(t, r)
			pass(time.Hour)
			r.save(report())
			pass(time.Hour)
			openAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.")
			wantSilent(t, r)
		},
		"the program waits by itself while turn admission is closed": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); time.Sleep(time.Minute) }))
			r.daemon.receipt = accepted
			r.launch()
			r.turn("m1", "Do m1.").next()
			closeAdmission(t, r)
			pass(time.Hour)
			r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome {
				r.save(waitUntil(firstLaunch, time.Now().Add(3*time.Hour)))
				return agentruntest.Outcome{}
			})
			pass(time.Hour)
			openAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.")
			wantSilent(t, r)
		},
		"a person stops the turn in which the worker reported while turn admission was closed": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); time.Sleep(time.Minute) }))
			r.daemon.receipt = accepted
			r.launch()
			r.turn("m1", "Do m1.").next()
			closeAdmission(t, r)
			pass(time.Hour)
			go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome { r.save(report()); return turn.Hold() })
			pass(time.Minute)
			r.stopTurn(r.running()).next()
			pass(time.Minute)
			openAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.")
			wantSilent(t, r)
		},
		"the worker reports in the new try of a turn of the program that failed while turn admission was closed": func(t *testing.T) {
			var r *rig
			r = worker(t, does(func() { r.startTask(firstLaunch); time.Sleep(time.Minute) }), does(func() { time.Sleep(time.Minute); r.save(report()) }))
			r.daemon.receipt = accepted
			r.agent.Steering = true
			r.agent.Steered = func(text string) string {
				t.Errorf("a turn that worked got %q", text)
				return legionacp.OutcomeInjected
			}
			r.launch()
			r.turn("m1", "Do m1.").next()
			closeAdmission(t, r)
			pass(time.Hour)
			r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
			pass(time.Hour)
			openAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do m1.", "failed with an error of the model")
			wantSilent(t, r)
		},
		"a person's message with the key of a launch": func(t *testing.T) {
			r := worker(t)
			r.launch()
			r.view("write").hearsOf("d-1", map[string]any{legionacp.KeyMessageKey: "agent.s1.legion-task-waiting/LEG-9/b1/1/s1"})
			pass(time.Minute)
			wantPrompts(t, r, "A task waits for you.")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, play)
		})
	}
}

func TestATurnThatShowsNoSilenceIsNotJudged(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		prepare func(r *rig)
		during  func(r *rig)
		ends    agentruntest.Outcome
	}{
		"the agent is a controller":  {prepare: func(r *rig) { r.settings.Agent.Issue = "" }},
		"a person stopped the turn":  {during: func(r *rig) { r.stopTurn(r.running()) }},
		"the turn failed":            {prepare: func(r *rig) { r.settings.NewTries = 0 }, ends: agentruntest.Overloaded()},
		"the model refused the turn": {prepare: func(r *rig) { r.settings.NewTries = 0 }, ends: agentruntest.Outcome{Stop: acp.StopReasonRefusal}},
		"a message receives busy": {during: func(r *rig) {
			answer := r.turn("m2", "Do m2.").next()
			busy, ok := answer.(launcherwire.TurnBusy)
			if !ok || busy.Turn != r.running() {
				r.t.Fatalf("the delivery answered %+v, want busy for turn %s", answer, r.running())
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := worker(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					r.startTask(firstLaunch)
					select {
					case <-finish:
						return tc.ends
					case <-turn.Done():
						return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
					}
				}
				if tc.prepare != nil {
					tc.prepare(r)
				}
				r.launch()
				r.turn("m1", "Do m1.").next()
				pass(time.Second)
				if tc.during != nil {
					tc.during(r)
					pass(time.Second)
				}
				close(finish)
				pass(time.Minute)
				wantPrompts(t, r, "Do m1.")
				wantSilent(t, r)
				if ends := r.daemon.ends(); len(ends) != 1 {
					t.Fatalf("the daemon got %d ends, want one", len(ends))
				}
			})
		})
	}
}

func TestTheEndOfATurnNamesEachTaskThatItWorkedOn(t *testing.T) {
	t.Parallel()
	for name, away := range map[string]bool{"Dispatch takes the report": false, "Dispatch is away": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				next := journal.Launch{Issue: "LEG-7", Task: "check", Attempt: "a2", Number: 1, BindingID: "b2"}
				var r *rig
				waits := func() { r.save(waitUntil(next, time.Now().Add(time.Hour))) }
				r = worker(t, does(func() {
					r.startTask(firstLaunch)
					r.save(report())
					r.startTask(next)
					waits()
				}), does(waits))
				r.daemon.receipt = accepted
				r.daemon.dispatchAway(away)
				r.launch()
				r.says("m1")
				r.says("m2")
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				reported := firstLaunch
				reported.Task = ""
				ends := r.daemon.ends()
				if len(ends) != 2 || !reflect.DeepEqual(ends[0].Launches, []journal.Launch{next, reported}) || !reflect.DeepEqual(ends[1].Launches, []journal.Launch{next}) {
					t.Fatalf("the daemon got the ends %+v, want the first with both tasks and the second with the task that is open", ends)
				}
			})
		})
	}
}

func TestTheEndOfATurnNamesNoReportOfTheTurnAfterIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		next := journal.Launch{Issue: "LEG-7", Task: "check", Attempt: "a2", Number: 1, BindingID: "b2"}
		reported := firstLaunch
		reported.Task = ""
		r := newRig(t)
		r.settings.Agent.Role = "implementer"
		r.daemon.receipt = accepted
		var program *slowEnd
		r.wrap = func(inner agentrun.Program) agentrun.Program {
			program = newSlowEnd(inner)
			return program
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				r.startTask(next)
			}
			return agentruntest.Outcome{}.WithoutRow()
		}
		r.launch()
		r.turn("m1", "Do it.")
		<-program.reached
		r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome {
			r.save(report())
			return agentruntest.Outcome{}
		})
		close(program.save)
		pass(time.Minute)
		ends := r.daemon.ends()
		if len(ends) < 2 || !reflect.DeepEqual(ends[0].Launches, []journal.Launch{next}) || !reflect.DeepEqual(ends[1].Launches, []journal.Launch{next, reported}) {
			t.Fatalf("the daemon got the ends %+v, want the report with the second turn alone", ends)
		}
	})
}

func architect(t *testing.T, steps ...step) *rig {
	t.Helper()
	r := worker(t, steps...)
	r.settings.Agent.Role = "architect"
	r.daemon.receipt = accepted
	return r
}

func withRole(launch journal.Launch, role string) journal.Launch {
	launch.Role = role
	return launch
}

func TestAnArchitectIsAskedOnceAboutItsAcceptanceAndItsRetro(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"acceptance", "retro"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				task := withRole(firstLaunch, role)
				var r *rig
				r = architect(t, does(func() { r.startTask(task) }))
				r.launch()
				r.says("m1")
				wantPrompts(t, r, "Do m1.", asksReport)
				wantPrompts(t, r, "Do m1.", "the project's controller hears of it")
				wantSilent(t, r, task)
				r.says("m2")
				r.says("m3")
				wantPrompts(t, r, "Do m1.", asksReport, "Do m2.", "Do m3.")
				wantSilent(t, r, task, task, task)
			})
		})
	}
}

func TestAnArchitectThatAnswersTheQuestionAboutItsAcceptanceIsNotSilent(t *testing.T) {
	t.Parallel()
	task := withRole(firstLaunch, "acceptance")
	for name, answers := range map[string]func(r *rig){
		"it reports":         func(r *rig) { r.save(report()) },
		"it declares a wait": func(r *rig) { r.save(waitUntil(task, time.Now().Add(time.Hour))) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				r = architect(t, does(func() { r.startTask(task) }), does(func() { answers(r) }))
				r.launch()
				r.says("m1")
				wantPrompts(t, r, "Do m1.", asksReport)
				wantSilent(t, r)
			})
		})
	}
}

func TestAnArchitectIsNotAsked(t *testing.T) {
	t.Parallel()
	acceptance := withRole(firstLaunch, "acceptance")
	for name, turn := range map[string]func(r *rig){
		"about a design":                                   func(r *rig) { r.startTask(withRole(firstLaunch, "architect")) },
		"about an implementation of its own":               func(r *rig) { r.startTask(withRole(firstLaunch, "implementer")) },
		"about a task whose role Dispatch does not say":    func(r *rig) { r.startTask(firstLaunch) },
		"about an acceptance for which it declared a wait": func(r *rig) { r.startTask(acceptance); r.save(waitUntil(acceptance, time.Now().Add(time.Hour))) },
		"about an acceptance that it reported":             func(r *rig) { r.startTask(acceptance); r.save(report()) },
		"after a start that Dispatch did not answer": func(r *rig) {
			r.taskState(launcherwire.TaskFailed{Reason: "Dispatch did not answer.", Session: "s1", At: time.Now().UTC().Truncate(time.Millisecond)})
		},
		"without a task": func(*rig) {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				r = architect(t, does(func() { turn(r) }))
				r.launch()
				r.says("m1")
				wantPrompts(t, r, "Do m1.")
				wantSilent(t, r)
			})
		})
	}
}

func TestAnArchitectIsAskedOnceToStartAnAcceptanceThatWaits(t *testing.T) {
	t.Parallel()
	next := journal.Launch{Issue: "LEG-7", Task: "accept", Role: "acceptance", Attempt: "a2", Number: 1, BindingID: "b2"}
	for name, tc := range map[string]struct {
		turn   func(r *rig)
		waits  journal.Launch
		asked  bool
		then   func(r *rig)
		after  []string
		silent []journal.Launch
	}{
		"it goes on without a start": {waits: next, asked: true, silent: []journal.Launch{next}},
		"it starts it when it is asked, and says nothing": {waits: next, asked: true, then: func(r *rig) { r.startTask(next) },
			after: []string{"your task `accept` of LEG-7 is still open"}, silent: []journal.Launch{next, next}},
		"it starts it when it is asked, and reports": {waits: next, asked: true,
			then: func(r *rig) { r.startTask(next); r.save(reportOf(next.Attempt, next.Number, 0)) }},
		"it starts it and reports":                        {turn: func(r *rig) { r.startTask(next); r.save(reportOf(next.Attempt, next.Number, 0)) }, waits: next},
		"a design waits":                                  {waits: withRole(next, "architect")},
		"a task waits whose role the daemon does not say": {waits: withRole(next, "")},
		"it works on a design that is open":               {turn: func(r *rig) { r.startTask(withRole(firstLaunch, "architect")) }, waits: next},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *rig
				told := make(chan struct{})
				r = architect(t, does(func() {
					<-told
					if tc.turn != nil {
						tc.turn(r)
					}
				}), does(func() {
					if tc.then != nil {
						tc.then(r)
					}
				}))
				r.launch()
				r.turn("m1", "Do m1.").next()
				synctest.Wait()
				if err := r.daemon.orders().TaskWaits(r.opened, tc.waits); err != nil {
					t.Fatal(err)
				}
				prompts := []string{"Do m1."}
				close(told)
				pass(time.Minute)
				if !tc.asked {
					wantPrompts(t, r, prompts...)
					wantSilent(t, r)
					return
				}
				prompts = append(append(prompts, asksStart), tc.after...)
				wantPrompts(t, r, prompts...)
				wantSilent(t, r, tc.silent[:min(1, len(tc.silent))]...)
				r.says("m2")
				wantPrompts(t, r, append(prompts, "Do m2.")...)
				wantSilent(t, r, tc.silent...)
			})
		})
	}
}

func TestTheNoticeOfAnAcceptanceThatComesAfterTheDaemonsWordIsAskedAbout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		next := journal.Launch{Issue: "LEG-7", Task: "accept", Role: "acceptance", Attempt: "a2", Number: 1, BindingID: "b2"}
		r := architect(t)
		r.launch()
		r.says("m1")
		if err := r.daemon.orders().TaskWaits(r.opened, next); err != nil {
			t.Fatal(err)
		}
		r.view("write").hearsOf("d-1", waiting(next))
		wantPrompts(t, r, "Do m1.", "A task waits for you.", asksStart)
		next.Task, next.BindingID = "", ""
		wantSilent(t, r, next)
	})
}

func TestAnArchitectThatWasStartedAnewIsAskedOnceToStartItsAcceptance(t *testing.T) {
	t.Parallel()
	for role, asked := range map[string]bool{"acceptance": true, "retro": true, "architect": false, "": false} {
		t.Run(cmp.Or(role, "a role that Dispatch did not say"), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				task := withRole(firstLaunch, role)
				r := architect(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { turn.Show(); return turn.Hold() }
				r.launch()
				r.turn("m1", "Do m1.").next()
				r.startTask(task)
				r.crash()
				r.does()
				r.launch()
				pass(time.Hour)
				r.says("m2")
				if !asked {
					wantPrompts(t, r, "Do m1.", again, "Do m2.")
					wantSilent(t, r)
					return
				}
				wantPrompts(t, r, "Do m1.", again, asksStart, "Do m2.")
				wantSilent(t, r, task, task)
			})
		})
	}
}
