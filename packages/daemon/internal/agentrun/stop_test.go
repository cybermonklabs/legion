package agentrun_test

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func TestStopIsSavedBeforeTheProgramHearsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var saved bool
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			outcome := turn.Hold()
			kept, err := journal.Open(r.settings.Journal, time.Now)
			if err != nil {
				t.Error(err)
				return outcome
			}
			open, _ := kept.OpenTurn()
			saved = open.Stopped
			return outcome
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		if !saved {
			t.Fatal("the program was told to stop before the stop was on the disk")
		}
		pass(time.Second)
		wantReasons(t, r, launcherwire.EndReasonStopped)
		wantStarted(t, r.turn("m1", "Do it.").next(), r.daemon.ends()[0].Turn)
	})
}

func TestStopOfATurnThatDoesNotRunDoesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		wantStop(t, r.stopTurn("an old turn").next(), launcherwire.StopOutcomeNothing)
		r.turn("m1", "Do it.").next()
		wantStop(t, r.stopTurn("an old turn").next(), launcherwire.StopOutcomeNothing)
		for _, request := range r.agent.Requests() {
			if request.Method == acp.AgentMethodSessionCancel {
				t.Fatal("the program was told to stop a turn that nobody stopped")
			}
		}
	})
}

func TestStopThatTheProgramIgnoresIsNotKnown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			outcome := turn.Hold()
			time.Sleep(10 * time.Second)
			return outcome
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		asked := time.Now()
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeNotKnown)
		if waited := time.Since(asked); waited != launcherwire.StopTimeout {
			t.Fatalf("the answer came after %s, want %s", waited, launcherwire.StopTimeout)
		}
		pass(10 * time.Second)
		wantReasons(t, r, launcherwire.EndReasonStopped)
	})
}

func TestStopHoldsBackTheMessagesOfItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Shown." {
				turn.Show()
			}
			return turn.Hold()
		}
		r.launch()
		first := r.turn("m1", "Not shown.")
		if _, busy := r.turn("m2", "Busy.").next().(launcherwire.TurnBusy); !busy {
			t.Fatal("a second message did not get busy")
		}
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		wantRefused(t, first.next(), launcherwire.RefusalStopped)
		wantRefused(t, r.turn("m2", "Busy.").next(), launcherwire.RefusalStopped)

		if _, started := r.turn("m3", "Shown.").next().(launcherwire.TurnStarted); !started {
			t.Fatal("a message after the stop got no turn")
		}
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		wantRefused(t, r.turn("m1", "Not shown.").next(), launcherwire.RefusalStopped)
		wantRefused(t, r.turn("m2", "Busy.").next(), launcherwire.RefusalStopped)
		wantPrompts(t, r, "Not shown.", "Shown.")
	})
}

func TestMessageAfterTheStopGetsItsTurnWhenTheStoppedOneEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "Do it." {
				return agentruntest.Outcome{}
			}
			outcome := turn.Hold()
			time.Sleep(10 * time.Second)
			return outcome
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		stopped := r.stopTurn(r.running())
		second := r.turn("m2", "And this.")
		second.silent()
		wantStop(t, stopped.next(), launcherwire.StopOutcomeNotKnown)
		if _, started := second.next().(launcherwire.TurnStarted); !started {
			t.Fatal("a message that came after the stop got no turn")
		}
		wantPrompts(t, r, "Do it.", "And this.")
	})
}

func TestCancelWithoutAStopIsAnInterruption(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs == 1 {
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.")
		if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
		}
		wantReasons(t, r, launcherwire.EndReasonInterrupted)
		r.launch()
		wantPrompts(t, r, "Do it.", "was interrupted")
	})
}
