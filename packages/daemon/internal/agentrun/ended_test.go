package agentrun_test

import (
	"errors"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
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
		r.save(report())
		return agentruntest.Outcome{}
	}
	r.launch()
	r.daemon.dispatchAway(true)
	r.turn("m1", "Do it.").next()
	pass(time.Minute)
	return r
}

func TestTheStateNamesTheLastTurnThatEnded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		wantState := func(when string, runs, ended string) {
			t.Helper()
			if got := r.daemon.last(); got.Conversation == "" || got.Turn != runs || got.Ended != ended {
				t.Errorf("%s: the state is %+v, want the open turn %q and the ended turn %q", when, got, runs, ended)
			}
		}
		wantState("before the first turn", "", "")
		r.turn("m1", "Do it.").next()
		pass(time.Minute)
		first := r.daemon.ends()[0].Turn
		wantState("after the first turn", "", first)

		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.Until(finish)
			return agentruntest.Outcome{}
		}
		r.turn("m2", "Go on.").next()
		pass(time.Second)
		wantState("in the second turn", r.running(), first)
		r.daemon.set(func(d *daemon) { d.down = true })
		close(finish)
		pass(time.Minute)
		if ended := r.daemon.last().Ended; ended == "" || ended == first {
			t.Errorf("the daemon does not take the end of the second turn, and the state names %q", ended)
		}
		r.daemon.set(func(d *daemon) { d.down = false })
		pass(10 * time.Minute)
		second := r.daemon.ends()[1].Turn
		wantState("after the second turn", "", second)
		r.daemon.set(func(d *daemon) { d.states = nil })
		r.dies()
		wantState("in a new launcher", "", second)
		r.agent.Play = compacts("completed")
		r.wantCompaction(r.compact(), true, "")
		wantState("after a compaction", "", second)
		r.dies()
		wantState("in a new launcher after a compaction", "", second)
	})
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

func TestAnAgentThatEndedDoesNotWaitForASavedWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.down = true
		r.save(wait())
		r.host.die()
		pass(20 * time.Second)
		if r.goesOn() {
			t.Fatal("the agent has ended, and the launcher waits for the answer to a request that is no report")
		}
	})
}

func TestAnAgentThatEndedWaitsUntilTheDaemonHearsOfAReportThatNobodyCanRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.down = true
		if err := os.WriteFile(r.savedPath(uuid.NewString()), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.host.die()
		pass(time.Hour)
		if !r.goesOn() {
			t.Fatal("the launcher ended, and nobody but its log knows of the report that nobody can read")
		}
		r.daemon.set(func(d *daemon) { d.down, d.reports = false, nil })
		pass(time.Hour)
		if r.goesOn() || len(r.daemon.reports) != 1 {
			t.Fatalf("the daemon is back: the launcher goes on: %t, and the daemon heard %q, want one word about the report and the end", r.goesOn(), r.daemon.reports)
		}
	})
}
