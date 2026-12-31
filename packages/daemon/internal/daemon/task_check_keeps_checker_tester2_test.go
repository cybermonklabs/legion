package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The tests in this file use the checker rig of task_check_keeps_checker_test.go for three more cases of a done
// issue's checker: a stop of the issue that comes after a reconcile kept the checker, an operator's stop of the kept
// checker's claim, and a tree whose linger has passed while the check is still open.

// TestAStopAfterTheKeepReleasesTheChecker: a stop of the done issue that comes while its open check keeps the
// checker, after a reconcile kept it, releases the checker's task and stops its process, and the line says why.
func TestAStopAfterTheKeepReleasesTheChecker(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	rig.openCheck(checkerTask.role)
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the done issue's reconcile with an open production check")
	if t.Failed() {
		return
	}
	if _, err := rig.st.Pool().Exec(t.Context(), `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	rig.reconcile()
	rig.requireReleased(checkerTask.key, "the reconcile after a stop of the done issue whose open check kept its checker")
	rig.requireReleaseLine("the reconcile after a stop of the done issue whose open check kept its checker",
		map[string]string{checkerTask.key: "stopped"}, nil)
}

// TestAnOperatorStopOfAKeptCheckerStopsItAndNoReconcileStartsItAgain: an operator's stop of the claim of a checker
// that a done issue's open check keeps ends its process, and the reconciles of the done issue after it start no
// process: the kept task holds the checker's task, not its process.
func TestAnOperatorStopOfAKeptCheckerStopsItAndNoReconcileStartsItAgain(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	rig.openCheck(checkerTask.role)
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the done issue's reconcile with an open production check")
	if t.Failed() {
		return
	}
	launched := rig.launched[checkerTask.key]
	if err := launched.machine.Handle(t.Context(), supervise.RequestStop{Claim: launched.launch.Claim, By: supervise.AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("the operator's stop of the kept checker %s: %v", launched.launch.Claim, err)
	}
	testwait.Returns(t, "the stopped checker's machine's decisions in flight to end", launched.machine.Wait)
	// An asked stop ends the process through the runtime's Release (supervise Machine.release), not its Stop.
	if releases := checkerReleasesOf(rig, launched.launch.ProcessLocator); releases != 1 {
		t.Errorf("the operator's stop made %d releases of the kept checker's process, want one", releases)
	}
	if o, err := rig.r.rt.Probe(t.Context(), *launched.launch.ProcessLocator); err != nil || o.Kind == runtime.Alive {
		t.Errorf("after the operator's stop the kept checker's process probes %v, %v; want it gone", o.Kind, err)
	}
	starts := len(rig.r.rt.CallsOf("Spawn")) + len(rig.r.rt.CallsOf("Resume"))
	rig.reconcile()
	rig.reconcile()
	testwait.Returns(t, "the stopped checker's machine's decisions in flight to end", launched.machine.Wait)
	if got := len(rig.r.rt.CallsOf("Spawn")) + len(rig.r.rt.CallsOf("Resume")); got != starts {
		t.Errorf("the reconciles of the done issue after the operator's stop of its kept checker started %d processes, want none", got-starts)
	}
	held, found, err := rig.st.ReadClaim(t.Context(), launched.launch.Claim)
	if err != nil || !found || held.State != supervise.StateQueued || held.Locator != nil {
		t.Errorf("after the operator's stop and two reconciles the checker is %s with process %+v (found %t, %v); want it queued with no process",
			held.State, held.Locator, found, err)
	}
	t.Logf("the reconciles after the operator's stop asked Dispatch %d times to close the checker's task", rig.client.closes(checkerTask.key))
}

// TestACheckerStaysPastItsTreesLingerWhileItsCheckIsOpen: the linger of the done root has passed, but its check is
// still open. The close waits for the open check (workflow/check.go checkClosed re-arms the linger's close when the
// last one closes), so the checker stays, live and reachable, and every other task is released.
func TestACheckerStaysPastItsTreesLingerWhileItsCheckIsOpen(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask, builderTask)
	if _, err := rig.st.Pool().Exec(t.Context(), `update issues set linger_until = now() - interval '1 hour' where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	rig.openCheck(checkerTask.role)
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the reconcile of a done root past its linger with an open production check")
	rig.requireReleased(builderTask.key, "the reconcile of a done root past its linger with an open production check")
	rig.requireReleaseLine("the reconcile of a done root past its linger with an open production check",
		map[string]string{builderTask.key: "done"}, map[string]string{checkerTask.key: "open production check"})
	if t.Failed() {
		return
	}
	rig.requireMessageReaches(checkerTask.key, "a message to the checker of a root past its linger")
}

// checkerReleasesOf counts the runtime's releases of the process at locator: the end an asked stop makes.
func checkerReleasesOf(rig *checkerRig, locator *runtime.Locator) int {
	releases := 0
	for _, call := range rig.r.rt.CallsOf("Release") {
		if call.Released.Claim == locator.Claim && call.Released.Locator != nil && call.Released.Locator.Incarnation == locator.Incarnation {
			releases++
		}
	}
	return releases
}
