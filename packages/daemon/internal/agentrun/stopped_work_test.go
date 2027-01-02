package agentrun_test

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func firstRun(run string) bool { return run == "g1" }

func startsAgain(r *rig) {
	r.t.Helper()
	if err := r.end(); err != nil {
		r.t.Fatal(err)
	}
	r.launch()
}

func startsAndHolds(r *rig, turn *agentruntest.Turn) agentruntest.Outcome {
	r.startTask(firstLaunch)
	return turn.Hold()
}

func TestAWorkerHearsNothingOfWorkThatWasStoppedBetweenTwoRuns(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		play   play
		tries  int
		closed bool
		next   func(r *rig)
		goesOn string
	}{
		"its process was ended in the turn": {play: startsAndHolds, next: startsAgain, goesOn: wasCut},
		"its program died in the turn":      {play: startsAndHolds, next: func(r *rig) { r.crash(); r.launch() }, goesOn: wasCut},
		"its pod ended in the turn":         {play: startsAndHolds, next: (*rig).dies, goesOn: wasCut},
		"its turn failed and waits for a new try": {play: func(r *rig, _ *agentruntest.Turn) agentruntest.Outcome {
			r.startTask(firstLaunch)
			return agentruntest.Overloaded()
		}, tries: 3, next: startsAgain, goesOn: newTry},
		"its turn was cancelled for a call that did not end": {play: startsAndHangs, closed: true, next: (*rig).dies, goesOn: words},
		"it was to be asked about its task": {play: func(r *rig, _ *agentruntest.Turn) agentruntest.Outcome {
			r.startTask(firstLaunch)
			time.Sleep(time.Second)
			return agentruntest.Outcome{}
		}, closed: true, next: startsAgain, goesOn: "Your last turn ended and left a task of yours open."},
		"it waited with its task open": {play: func(r *rig, _ *agentruntest.Turn) agentruntest.Outcome {
			r.startTask(firstLaunch)
			r.save(waitUntil(firstLaunch, time.Now().Add(10*time.Hour)))
			return agentruntest.Outcome{}
		}, next: startsAgain, goesOn: asksStart},
	} {
		for when, stopped := range map[string]bool{"and its work was stopped": true, "and nobody stopped its work": false} {
			t.Run(name+" "+when, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := hungWorker(t, tc.play)
					r.settings.NewTries = tc.tries
					r.launch()
					r.turn("m1", "Do m1.").next()
					if tc.closed {
						closeAdmission(t, r)
						pass(2 * time.Hour)
					}
					if stopped {
						r.settings.Stopped = firstRun
					}
					tc.next(r)
					pass(time.Hour)
					r.says("m2")
					if !stopped {
						if got := r.prompts(); !strings.Contains(strings.Join(got[1:], "\n"), tc.goesOn) {
							t.Errorf("the prompts are %q, want one with %q", got, tc.goesOn)
						}
						return
					}
					wantPrompts(t, r, "Do m1.", "Do m2.")
					startsAgain(r)
					pass(time.Hour)
					wantPrompts(t, r, "Do m1.", "Do m2.")
					wantSilent(t, r)
				})
			})
		}
	}
}

func TestATurnAfterTheStopOfEarlierWorkIsStillOwed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := hungWorker(t, startsAndHolds, startsAndHolds, startsAndHolds)
		r.launch()
		r.turn("m1", "Do m1.").next()
		r.settings.Stopped = firstRun
		startsAgain(r)
		r.turn("m2", "Do m2.").next()
		startsAgain(r)
		pass(time.Minute)
		wantPrompts(t, r, "Do m1.", "Do m2.", wasCut)
	})
}

func TestTheLastStateSaysWhetherTheAgentOwesATurn(t *testing.T) {
	t.Parallel()
	answers := func(outcome func() agentruntest.Outcome) play {
		return func(*rig, *agentruntest.Turn) agentruntest.Outcome { return outcome() }
	}
	completes := answers(func() agentruntest.Outcome { return agentruntest.Outcome{} })
	holds := func(_ *rig, turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() }
	for name, tc := range map[string]struct {
		play  play
		tries int
		then  func(r *rig)
		owes  bool
	}{
		"in a turn":                   {play: holds, owes: true},
		"after a turn that completed": {play: completes},
		"after a turn that failed and gets a new try": {play: answers(agentruntest.Overloaded), tries: 3, owes: true},
		"after a turn that failed for good":           {play: answers(agentruntest.Overloaded)},
		"after a turn that somebody stopped": {play: holds, then: func(r *rig) {
			wantStop(r.t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := hungWorker(t, tc.play)
				r.settings.NewTries = tc.tries
				r.launch()
				r.turn("m1", "Do m1.").next()
				if tc.then != nil {
					tc.then(r)
				}
				pass(time.Millisecond)
				states := r.daemon.all()
				if last := states[len(states)-1]; last.OwesTurn != tc.owes || (last.Turn != "") != (name == "in a turn") {
					t.Errorf("the last state is %+v, want it to say that the agent owes a turn: %t", last, tc.owes)
				}
			})
		})
	}
}
