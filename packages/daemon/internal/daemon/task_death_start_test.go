package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A task worker whose process dies starts again through its machine only when it holds a task of its own (an
// operator's, the workflow's or a start row's) (INFRA-10393). The task roster's pass starts such a worker only for a
// role that an agent program runs (runSelectedTask), so its machine starts it once, as after a prompt retirement. A
// worker that holds its task launch's delivery, or no task, stays the roster's: its death queues it with its task kept
// for the roster (EndKeptTask), charges no launch failure, asks the roster for nothing, and its machine starts nothing.
// The roster's next pass then starts the worker that holds its launch's delivery as the next launch of its task, and
// starts nothing for the worker whose task is reported. The worker that holds its own task is bound to its tree's
// lifecycle, so the death's route alone decides its start, not the tree's admission
// (TestATaskOnlyWorkerThatHoldsAnOperatorsTaskStartsAgainOnce).
func TestADeadTaskWorkerStartsThroughItsMachineOnlyForATaskOfItsOwn(t *testing.T) {
	t.Parallel()
	const (
		ownTask    = "an operator's task"
		launchTask = "its task launch's delivery"
		noTask     = "no task, as its task is reported"
	)
	for _, tc := range []struct {
		name string
		hold string
	}{
		{name: "a worker bound to its tree holds " + ownTask, hold: ownTask},
		{name: "a worker holds " + launchTask, hold: launchTask},
		{name: "a worker holds " + noTask, hold: noTask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, tc.hold == ownTask)
			var own string
			if tc.hold != launchTask {
				rig.workTheLaunch("completed")
				rig.reportTheLaunch()
			}
			if tc.hold == ownTask {
				rig.handle(supervise.RequestDeliver{Claim: rig.token, Task: "Carry on with the plan.", Reason: "the operator's task"})
				p := rig.claim().Pending
				if p == nil || p.TaskLaunch != nil || p.Relaunch() {
					t.Fatalf("the premise: after the operator's deliver the tester holds %+v, want the operator's task", p)
				}
				own = p.ID
				sentPrompt(t, rig, own, 1)
			}
			held := rig.claim()
			if p := held.Pending; held.Locator == nil || !held.ProcessEndedAt().IsZero() || tc.hold == ownTask && held.TreeEpoch == 0 ||
				tc.hold == launchTask && (p == nil || p.TaskLaunch == nil) || tc.hold == noTask && p != nil {
				t.Fatalf("the premise: the tester is %s at tree epoch %d with process %+v (ended %+v) and holds %+v; want a live process, "+
					"a bound epoch for the worker that holds its own task, and the tester holding %s", held.State, held.TreeEpoch, held.Locator,
					held.ProcessEnded, p, tc.hold)
			}
			before, asked, launch := rig.starts(), asks.count(), rig.latest().Launch

			err := rig.machine.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *held.Locator, Kind: runtime.Gone, At: time.Now()}})
			testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)

			c := rig.claim()
			t.Logf("after the death: error %v; %d asks of the roster; starts %d -> %d; claim %s generation %d at tree epoch %d, its end kept its task %t, "+
				"budgets %+v -> %+v, process %+v (ended %+v), pending %+v", err, asks.count()-asked, before, rig.starts(), c.State, c.Generation,
				c.TreeEpoch, c.EndKeptTask, held.Budgets, c.Budgets, c.Locator, c.ProcessEnded, c.Pending)
			if err != nil {
				t.Fatalf("the death of the tester that holds %s returned %v, want no error\n%s", tc.hold, err, asks.log())
			}
			if tc.hold == ownTask {
				if rig.starts() != before+1 || asks.count() != asked {
					t.Fatalf("after the death of the tester that holds %s it made %d process starts and its machine asked the roster %d times; "+
						"want exactly one start by its machine and no ask: the roster's pass starts a worker that holds a task of its own only for a "+
						"role that an agent program runs\n%s",
						tc.hold, rig.starts()-before, asks.count()-asked, asks.log())
				}
				// Duplicates: the started tester boots and is sent the operator's task again, and a later roster pass starts nothing more.
				rig.boot()
				sentPrompt(t, rig, own, 2)
				rig.rosterPass("a roster pass after the started tester was sent the operator's task")
				asks.answer(rig, "after the started tester was sent the operator's task")
				if starts := rig.starts(); starts != before+1 {
					t.Fatalf("after the started tester was sent the operator's task, %d processes in all started since the death; want exactly one\n%s",
						starts-before, asks.log())
				}
				return
			}
			if rig.starts() != before || asks.count() != asked || c.State != supervise.StateQueued || !c.EndKeptTask ||
				c.Budgets.LaunchFailures != held.Budgets.LaunchFailures || c.TreeEpoch != held.TreeEpoch {
				t.Fatalf("after the death of the tester that holds %s it made %d process starts, its machine asked the roster %d times, and it is %s "+
					"(its end kept its task: %t) with %d launch failures charged, at tree epoch %d; want no start, no ask, the claim queued with its task "+
					"kept for the roster, no launch failure charged and its tree epoch unchanged: the death went through the machine's relaunch\n%s",
					tc.hold, rig.starts()-before, asks.count()-asked, c.State, c.EndKeptTask, c.Budgets.LaunchFailures-held.Budgets.LaunchFailures,
					c.TreeEpoch, asks.log())
			}
			if tc.hold == launchTask {
				rig.reconcile("the roster's pass after the death")
				if l := rig.latest(); l.Launch != launch+1 || rig.starts() != before+1 {
					t.Fatalf("after the roster's pass the task's latest launch is %d and the tester made %d process starts; want launch %d and exactly one "+
						"start: the roster starts a dead worker that holds its launch's delivery\n%s", l.Launch, rig.starts()-before, launch+1, asks.log())
				}
				return
			}
			rig.rosterPass("a roster pass after the death")
			asks.answer(rig, "after the roster pass")
			if rig.starts() != before {
				t.Fatalf("after a roster pass the dead tester whose task is reported made %d process starts; want none\n%s", rig.starts()-before, asks.log())
			}
		})
	}
}
