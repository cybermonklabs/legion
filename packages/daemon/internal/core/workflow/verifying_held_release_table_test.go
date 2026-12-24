package workflow

import (
	"slices"
	"testing"
)

// When no task is verifying, settle restores the attestation wait even if the owner has stopped
// the task. It must not start the stopped task. After the owner releases the stop, the next settle
// starts the task at its saved step. The running control gets the same start in one settle.
func TestAStoppedTaskTheVerifyingHeldGetsItsAttestationWaitBack(t *testing.T) {
	t.Parallel()
	starts := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectStartCarriedTask && e.CarriedTask == "r" })
	}
	stopped := verifyingRunningState(TaskDone)
	stopped.Tasks[1].State, stopped.Tasks[1].Wait = TaskStopped, WaitVerifying
	released, effects := Step(stopped, NewSettle(500))
	if r := released.Tasks[1]; r.State != TaskStopped || r.Wait != WaitAttestation || starts(effects) {
		t.Fatalf("stopped r after a settle with nothing verifying = %+v, effects %v; want it still stopped, waiting for its attestation again",
			r, kindsOf(effects))
	}

	released.Tasks[1].State = TaskRunning
	after, effects := Step(released, NewSettle(600))
	if r := after.Tasks[1]; r.State != TaskRunning || r.Wait != "" || r.At != 1 || !starts(effects) {
		t.Errorf("r after its stop's release and a settle = %+v, effects %v; want it restarted at its step without waiting",
			r, kindsOf(effects))
	}

	control := verifyingRunningState(TaskDone)
	control.Tasks[1].Wait = WaitVerifying
	ran, effects := Step(control, NewSettle(500))
	if r := ran.Tasks[1]; r.State != TaskRunning || r.Wait != "" || r.At != 1 || !starts(effects) {
		t.Errorf("control, r running: r = %+v, effects %v; want it started at its step without waiting in one settle", r, kindsOf(effects))
	}
}
