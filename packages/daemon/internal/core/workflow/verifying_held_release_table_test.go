package workflow

import (
	"slices"
	"testing"
)

func TestAHeldTaskTheVerifyingHeldGetsItsAttestationWaitBack(t *testing.T) {
	t.Parallel()
	joins := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "r" })
	}
	held := verifyingRunningState(TaskDone)
	held.Tasks[1].State, held.Tasks[1].Wait = TaskHeld, WaitVerifying
	released, effects := Step(held, NewSettle(500))
	if r := released.Tasks[1]; r.State != TaskHeld || r.Wait != WaitAttestation || joins(effects) {
		t.Fatalf("held r after a settle with nothing verifying = %+v, effects %v; want it still held, waiting for its attestation again",
			r, kindsOf(effects))
	}

	released.Tasks[1].State = TaskRunning
	after, effects := Step(released, NewSettle(600))
	if r := after.Tasks[1]; r.State != TaskRunning || r.Wait != WaitJoin || r.At != 1 || !joins(effects) {
		t.Errorf("r after its hold's release and a settle = %+v, effects %v; want it rejoined at its step, waiting for its join",
			r, kindsOf(effects))
	}

	control := verifyingRunningState(TaskDone)
	control.Tasks[1].Wait = WaitVerifying
	ran, effects := Step(control, NewSettle(500))
	if r := ran.Tasks[1]; r.State != TaskRunning || r.Wait != WaitJoin || !joins(effects) {
		t.Errorf("control, r running: r = %+v, effects %v; want it given back its wait and rejoined in one settle", r, kindsOf(effects))
	}
}
