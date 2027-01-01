package agentrun_test

import (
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
			r.mayStart(firstLaunch)
			r.daemon.dispatchAway(true)
			key := r.save(waitFor(24 * time.Hour))
			r.declareWait(key)
			pass(time.Minute)
			gate := r.daemon.orders()
			wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{WaitsUnsent: true})
			wantAdmission(t, gate.CloseAdmission(), agentrun.Admission{Closed: true, WaitsUnsent: true})
			r.daemon.dispatchAway(false)
			pass(5 * time.Minute)
			wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{Closed: true})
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
