package agentrun_test

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

func (r *rig) goesOn() bool {
	r.t.Helper()
	select {
	case err := <-r.ended:
		r.ended <- err
		return false
	default:
		return true
	}
}

func agentWithAReport(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if turn.Text() == "Do it." {
			r.save(report())
		}
		return agentruntest.Outcome{}
	}
	r.launch()
	r.daemon.dispatchAway(true)
	r.turn("m1", "Do it.").next()
	pass(time.Minute)
	return r
}

func TestAnAgentThatEndedByItselfWaitsForTheAnswerToItsReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := agentWithAReport(t)
		r.host.die()
		pass(24 * time.Hour)
		if !r.goesOn() {
			t.Fatalf("the runner returned %v while a report had no answer: the next agent does the same work again", r.over())
		}
		tries := len(r.daemon.reports)
		if tries < 100 || tries > 2000 {
			t.Errorf("the report was sent %d times in a day", tries)
		}
		r.daemon.dispatchAway(false)
		pass(10 * time.Minute)
		if r.goesOn() {
			t.Fatal("the runner goes on after the report has its answer")
		}
		if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
		}
		wantReasons(t, r, launcherwire.EndReasonCompleted)
	})
}

func TestAStopDoesNotWaitForTheAnswerToAReport(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]func(r *rig){
		"while the agent runs":                    func(*rig) {},
		"while an agent that ended waits for one": func(r *rig) { r.host.die(); pass(time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := agentWithAReport(t)
				before(r)
				if !r.goesOn() {
					t.Fatal("the runner returned before the stop, so this test shows nothing")
				}
				r.stop()
				pass(20 * time.Second)
				if r.goesOn() {
					t.Fatal("Dispatch is away, and it holds the stop back for more than 20 seconds")
				}
				if err := r.over(); err != nil {
					t.Fatalf("the runner returned %v after the order to end", err)
				}
			})
		})
	}
}

func TestAnAgentThatEndedWaitsForTheAnswerToItsWait(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		saved func() launcherwire.SavedWait
		waits bool
	}{
		"for something outside its pod":               {saved: wait, waits: true},
		"for a job of its own, which is gone with it": {saved: func() launcherwire.SavedWait { w := wait(); w.OwnJob = true; return w }},
		"that is over": {saved: func() launcherwire.SavedWait { return waitFor(time.Second) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.startTask(firstLaunch)
				r.daemon.dispatchAway(true)
				r.save(tc.saved())
				r.host.die()
				pass(20 * time.Second)
				if r.goesOn() != tc.waits {
					t.Fatalf("the agent has ended, and the launcher waits for the answer to its wait: %t, want %t", !tc.waits, tc.waits)
				}
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				if r.goesOn() {
					t.Fatal("Dispatch has answered, and the launcher does not say that the agent has ended")
				}
			})
		})
	}
}
