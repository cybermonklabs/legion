package workflow

import (
	"slices"
	"testing"
)

func TestAStoppedTaskTheVerifyingHeldGetsItsAttestationWaitBack(t *testing.T) {
	t.Parallel()
	joins := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "r" })
	}
	stopped := verifyingRunningState(TaskDone)
	stopped.Tasks[1].State, stopped.Tasks[1].Wait = TaskStopped, WaitVerifying
	released, effects := Step(stopped, NewSettle(500))
	if r := released.Tasks[1]; r.State != TaskStopped || r.Wait != WaitAttestation || joins(effects) {
		t.Fatalf("stopped r after a settle with nothing verifying = %+v, effects %v; want it still stopped, waiting for its attestation again",
			r, kindsOf(effects))
	}

	released.Tasks[1].State = TaskRunning
	after, effects := Step(released, NewSettle(600))
	if r := after.Tasks[1]; r.State != TaskRunning || r.Wait != WaitJoin || r.At != 1 || !joins(effects) {
		t.Errorf("r after its stop's release and a settle = %+v, effects %v; want it rejoined at its step, waiting for its join",
			r, kindsOf(effects))
	}

	control := verifyingRunningState(TaskDone)
	control.Tasks[1].Wait = WaitVerifying
	ran, effects := Step(control, NewSettle(500))
	if r := ran.Tasks[1]; r.State != TaskRunning || r.Wait != WaitJoin || !joins(effects) {
		t.Errorf("control, r running: r = %+v, effects %v; want it given back its wait and rejoined in one settle", r, kindsOf(effects))
	}
}
