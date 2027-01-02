package agentrun_test

import (
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// Before Legion's daemon suspends an actor, the gate says what the runner still has to send out of it, which
// nothing sends while the actor is suspended: a declared wait that Dispatch has not answered (the daemon
// would not know of the wait, so nothing would wake the agent at its time), a report that Dispatch has not
// answered, and the end of a turn that the daemon has not confirmed. Each counts while it waits, and stops
// counting once it went out. The gate counts them while it is open and while it is closed.
//
// Control: an Admission that leaves any of the three false lets the daemon suspend the actor while it holds.
func TestTheGateCountsWhatTheRunnerStillHasToSend(t *testing.T) {
	t.Parallel()
	t.Run("a declared wait", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := start(t)
			r.startTask(firstLaunch)
			r.daemon.dispatchAway(true)
			deadline := time.Now().Add(24 * time.Hour)
			key := r.save(waitFor(24 * time.Hour))
			r.declareWait(key)
			pass(time.Minute)
			gate := r.daemon.orders()
			wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{WaitsUnsent: true, EarliestDeadline: deadline})
			wantAdmission(t, gate.CloseAdmission(), agentrun.Admission{Closed: true, WaitsUnsent: true, EarliestDeadline: deadline})
			r.daemon.dispatchAway(false)
			pass(5 * time.Minute)
			wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{Closed: true, EarliestDeadline: deadline})
		})
	})
	t.Run("a report and the end of its turn", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t)
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				r.save(report())
				return agentruntest.Outcome{}
			}
			r.launch()
			r.daemon.dispatchAway(true)
			r.turn("m1", "Do it.").next()
			pass(time.Hour)
			gate := r.daemon.orders()
			wantAdmission(t, gate.CloseAdmission(), agentrun.Admission{Closed: true, EndsUnsent: true, ReportsUnsent: true})
			r.daemon.dispatchAway(false)
			pass(5 * time.Minute)
			wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{Closed: true})
		})
	})
	t.Run("the end of a turn", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t)
			r.launch()
			r.daemon.set(func(d *daemon) { d.down = true })
			r.turn("m1", "Do it.").next()
			pass(time.Hour)
			gate := r.daemon.orders()
			wantAdmission(t, gate.CloseAdmission(), agentrun.Admission{Closed: true, EndsUnsent: true})
			r.daemon.set(func(d *daemon) { d.down = false })
			pass(5 * time.Minute)
			wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{Closed: true})
		})
	})
}

// A message that went in at the very end of a turn, which the model did not read, is owed a turn that the
// runner starts by itself. Envoy has settled that message already, so nothing else would wake the agent for
// it: the gate counts it as work owed until its turn starts.
//
// Control: leave Journal.Unread out of WorkOwed, and the gate says that the agent owes nothing.
func TestTheGateCountsATurnOwedForAMessageThatTheModelDidNotRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		s.unseen.Store(true)
		r.agent.Steering, r.agent.Unshown = true, true
		r.launch()
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "Do it." {
				return agentruntest.Outcome{}
			}
			turn.ShowSteered(<-turn.Steers())
			turn.Until(finish)
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		closeAdmission(t, r)
		close(finish)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		got := r.daemon.orders().AdmissionStatus()
		if !got.WorkOwed || got.TurnOpen {
			t.Fatalf("the gate says %+v after a turn that ended with a message that the model did not read, want work owed and no turn", got)
		}
	})
}

// A declared wait for the agent's own job holds a suspend while it stands, answered or not: from the moment the agent
// saves it, before the daemon's read of Dispatch can see it, until its time passes. The gate also says the earliest
// wake time of the waits that stand, which the daemon wakes a suspended actor before.
//
// Control (run first): a gate that counts a wait for the agent's own job only until Dispatch answers it lets the
// daemon suspend the actor before its own read sees the wait, and the case fails.
func TestTheGateHoldsAWaitForTheAgentsOwnJobWhileItStands(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.startTask(firstLaunch)
		deadline := time.Now().Add(2 * time.Hour)
		saved := waitFor(2 * time.Hour)
		saved.OwnJob = true
		r.declareWait(r.save(saved))
		pass(5 * time.Minute) // The runner sends a saved wait once it is older than a try (commandTry), so it is answered by now.
		gate := r.daemon.orders()
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{OwnJobWait: true, EarliestDeadline: deadline})
		pass(2 * time.Hour)
		if got := gate.AdmissionStatus(); got.OwnJobWait || !got.EarliestDeadline.IsZero() {
			t.Fatalf("the runner says %+v after the time of the wait passed, want no wait for the agent's own job and no deadline", got)
		}
	})
}

// Dispatch ends a declared wait for the agent's own job before its time once the agent has started a later turn
// (endTaskWaitThatIsOver in the daemon). The runner's hold of that wait ends with it, once the daemon has confirmed the
// end of the turn that saved the wait and the end of a later turn that was no compaction, which is what the daemon's
// rule reads. Until then the wait holds, also while the daemon cannot take the later end, so that no moment is left in
// which neither the runner nor the daemon holds the actor for it. The launch stays the same, and the wait's time is
// hours away.
//
// Controls (run first): a hold that ends only at the wait's time, one that ends before the daemon has confirmed the
// later end, one that takes a compaction for a later turn, and one that ends when the agent works in the later turn
// (the rule by which the launcher sends the wait no more) each fail a step.
func TestAWaitForTheAgentsOwnJobHoldsUntilTheDaemonHasWhatEndsItEarly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		saved, deadline := waitFor(6*time.Hour), time.Now().Add(6*time.Hour)
		saved.OwnJob = true
		var once sync.Once
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.HasPrefix(turn.Text(), "/compact") {
				turn.Compaction("in_progress")
				turn.Compaction("completed")
				return agentruntest.Outcome{}
			}
			turn.Show()
			once.Do(func() { r.save(saved) })
			return agentruntest.Outcome{}
		}
		r.launch()
		r.startTask(firstLaunch)
		gate := r.daemon.orders()
		holds := func(step string, want bool) {
			t.Helper()
			if got := gate.AdmissionStatus(); got.OwnJobWait != want || got.EarliestDeadline.Equal(deadline) != want {
				t.Fatalf("after %s the runner says %+v, want a wait for the agent's own job until %s: %t", step, got, deadline, want)
			}
		}
		r.turn("m1", "Wait for the build.").next()
		pass(5 * time.Minute)
		holds("the turn that saved the wait", true)
		r.wantCompaction(r.compact(), true, "")
		pass(5 * time.Minute)
		holds("a compaction whose end the daemon confirmed", true)
		r.daemon.set(func(d *daemon) { d.down = true })
		r.turn("m2", "Go on.").next()
		pass(time.Hour)
		holds("a later turn whose end the daemon does not have", true)
		r.daemon.set(func(d *daemon) { d.down = false })
		pass(5 * time.Minute)
		holds("a later turn whose end the daemon confirmed", false)
	})
}

// The daemon is told of each change of what the runner still has to send of its saved requests: a declared wait that
// Dispatch has not answered, and its answer. A suspend that the unsent wait held back can then come once it is sent,
// with no other report of the agent.
//
// Control (run first): a runner that tells the daemon only of a change of the ends of turns it has to send never says
// that the wait went out, and the case fails.
func TestTheDaemonIsToldWhenASavedWaitGoesOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.startTask(firstLaunch)
		told := func() (agentrun.State, bool) {
			r.daemon.mu.Lock()
			defer r.daemon.mu.Unlock()
			if len(r.daemon.states) == 0 {
				return agentrun.State{}, false
			}
			return r.daemon.states[len(r.daemon.states)-1], true
		}
		r.daemon.dispatchAway(true)
		r.declareWait(r.save(waitFor(24 * time.Hour)))
		pass(5 * time.Minute) // The runner tries to send a saved wait once it is older than a try (commandTry).
		if state, ok := told(); !ok || !state.WaitsUnsent {
			t.Fatalf("the daemon was last told %+v (%t) while Dispatch is away, want a declared wait still to send", state, ok)
		}
		r.daemon.dispatchAway(false)
		pass(5 * time.Minute)
		if state, _ := told(); state.WaitsUnsent {
			t.Fatalf("the daemon was last told %+v after the wait went out, want no wait still to send", state)
		}
	})
}
