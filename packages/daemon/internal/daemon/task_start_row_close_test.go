package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start row whose task start is no longer asked finishes at its next run and waits no more (INFRA-10393). The
// outbox keeps a start row of a task worker open only while the start it asked of the task roster stands
// (supervise.Machine.TaskStartWait, TestAStartRowsStartOfAReportedTaskWorkerSurvivesADaemonRestart). When the roster's
// pass answers and the worker's machine makes the start, the row's next run finishes it with no other start. When a
// person stops the worker while its start is asked, the row's next run finishes it with no start, and the roster's
// next pass answers the ask and starts nothing.
func TestAStartRowFinishesOnceItsTaskStartIsNoLongerAsked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop bool
	}{
		{name: "the roster's pass answers and the machine makes the start"},
		{name: "a person stops the worker while its start is asked", stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			rig.rosterPass("a roster pass after the end")
			before, asked := rig.starts(), asks.count()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			runStartRow(t, rig, row)
			if state, wait := startRowState(t, rig, row.ID), rig.machine.TaskStartWait(); state == "" || wait == nil || asks.count() == asked ||
				rig.starts() != before {
				t.Fatalf("the premise: after start row %d ran it is %q, its claim waits %v, its machine asked the roster %d times and made %d starts; "+
					"want the row open and waiting for the start it asked of the roster, and no start yet\n%s",
					row.ID, state, wait, asks.count()-asked, rig.starts()-before, asks.log())
			}
			want := before
			if tc.stop {
				rig.handle(supervise.RequestStop{Claim: rig.token, By: supervise.AskedByOperator})
				if c := rig.claim(); !c.StopHolds() {
					t.Fatalf("the premise: after the person's stop the tester is %s, its stop mark %d and its last start row %d; want its stop holding",
						c.State, c.StoppedStartRow, c.LastStartRow)
				}
			} else {
				rig.rosterPass("the roster pass after the row")
				asks.answer(rig, "after the roster pass")
				if want++; rig.starts() != want {
					t.Fatalf("the premise: after the roster's pass the tester made %d process starts; want the one its machine makes\n%s",
						rig.starts()-before, asks.log())
				}
				rig.boot()
			}

			runStartRow(t, rig, row)

			if state, wait := startRowState(t, rig, row.ID), rig.machine.TaskStartWait(); state != "" || wait != nil || rig.starts() != want {
				t.Fatalf("after %s, the next run of start row %d left it %q, its claim waits %v, and the tester made %d process starts; "+
					"want the row finished, no wait and %d starts: a row whose start is no longer asked waited again\n%s",
					tc.name, row.ID, state, wait, rig.starts()-before, want-before, asks.log())
			}
			rig.rosterPass("a later roster pass")
			asks.answer(rig, "after the later roster pass")
			if rig.starts() != want || rig.machine.TaskStartWait() != nil {
				t.Fatalf("after a later roster pass the tester made %d process starts and its claim waits %v; want %d starts and no wait\n%s",
					rig.starts()-before, rig.machine.TaskStartWait(), want-before, asks.log())
			}
		})
	}
}
