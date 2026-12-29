package agentrun_test

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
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
