package daemon_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// Two rules of the cores make a declared wait close woken while no deliver obligation of its wake
// opens, so the wait's obligation is not kept. Cores/Daemon/SessionsWake.lean's wake_passes takes
// the delivery core's own conditions for that Open (ReadyForTask) as a premise because of them, and
// each case below shows the premise failing on a run. When a core's rule changes so the wake's
// obligation opens, its case fails here: move it to TestStepSessionsRoutes as a check of the new
// rule, and drop the premise it justified.

// A person stopped the worker's task, and the plan still wants the worker for its step: the sessions
// core reads the worker as wanted (eligible ignores TaskStopped), so the wait's work point wakes it,
// while its facts say task_stopped, so the delivery core opens no obligation of the wake's task.
func TestAStoppedTasksWorkerIsWokenWithNoObligation(t *testing.T) {
	t.Parallel()
	evs := append(append(composedWorld(true), ready(fixedWorker, 5_000)), waitDeclared, waitWorkPoint)
	before, after, _ := runComposed(daemon.StepSessions, composedDefaults, evs)
	if err := wokenWithNoObligation(before, after); err != nil {
		t.Fatal(err)
	}
	if b := deliverySession(after, fixedWorker).Facts.Blocked; b != delivery.BlockedTaskStopped {
		t.Fatalf("the delivery core holds the worker blocked by %q, want %q", b, delivery.BlockedTaskStopped)
	}
	// The control: the same run with the task not stopped opens the wake's obligation.
	evs = append(append(composedWorld(false), ready(fixedWorker, 5_000)), waitDeclared, waitWorkPoint)
	before, after, _ = runComposed(daemon.StepSessions, composedDefaults, evs)
	if wokenWithNoObligation(before, after) == nil {
		t.Fatal("the run whose task is not stopped also leaves the wake with no obligation")
	}
}

// The worker declares wait w1 again while the task of its first wake is still held: the second
// wake's task has the same id (wait:<agent>/<wait id>), so the delivery core takes its task_ready as
// a repeat and opens nothing, and the second wait closes woken. Its work then rests on the first
// wake's obligation, which the table ends once a turn of the owner carries a notice of it.
func TestASecondWakeOfOneWaitIDOpensNoObligation(t *testing.T) {
	t.Parallel()
	again := sessionsEvent(sessions.NewWaitDeclared(fixedWaitAt+2*fixedWaitFor, sessions.WaitDeclared{Wait: fixedWait,
		Agent: fixedWorker, Run: "R1", For: fixedWaitFor}))
	evs := append(worldReady(false), waitDeclared, waitWorkPoint, again, waitWorkPoint)
	before, after, _ := runComposed(daemon.StepSessions, composedDefaults, evs)
	if _, held := deliveryTask(before, fixedWorker, fixedWakeTask); !held {
		t.Fatal("the first wake's task is not held when the second wake comes")
	}
	if _, held := tableEntry(before, sessions.KindWait, fixedWaitSubject); !held {
		t.Fatal("the second wait's entry is not held before its work point")
	}
	if _, held := tableEntry(after, sessions.KindWait, fixedWaitSubject); held {
		t.Fatal("the second wait's entry is still held after its work point")
	}
	if after.Delivery.Delivery.LastEpisode != before.Delivery.Delivery.LastEpisode {
		t.Fatalf("the delivery core opened an obligation at the second wake (last episode %d, was %d)",
			after.Delivery.Delivery.LastEpisode, before.Delivery.Delivery.LastEpisode)
	}
	// The control: the first wake of the same run opens one.
	_, first, _ := runComposed(daemon.StepSessions, composedDefaults, evs[:len(evs)-2])
	_, prefix, _ := runComposed(daemon.StepSessions, composedDefaults, evs[:len(evs)-3])
	if first.Delivery.Delivery.LastEpisode == prefix.Delivery.Delivery.LastEpisode {
		t.Fatal("the first wake opened no obligation either, so this case shows nothing of the second")
	}
}

// wokenWithNoObligation says nil where the worker's wait ended in the step from before to after, the
// delivery core holds the wake's task, and no deliver obligation carried by that task is in the table.
func wokenWithNoObligation(before, after daemon.SessionsState) error {
	if _, held := tableEntry(before, sessions.KindWait, fixedWaitSubject); !held {
		return errors.New("the wait's entry is not held before its work point")
	}
	if _, held := tableEntry(after, sessions.KindWait, fixedWaitSubject); held {
		return errors.New("the wait's entry is still held after its work point")
	}
	if _, held := deliveryTask(after, fixedWorker, fixedWakeTask); !held {
		return fmt.Errorf("the delivery core holds no task %s", fixedWakeTask)
	}
	if e, held := carriedEntry(after, fixedWorker+"/"+fixedWakeTask); held {
		return fmt.Errorf("the wake's obligation %+v is in the table", e)
	}
	return nil
}
