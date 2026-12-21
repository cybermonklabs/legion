package workflow

import (
	"slices"
	"testing"
)

// A task the owner stopped while the guard holds it for a verifying (it ran and waited for its
// attestation, so its wait is WaitVerifying, and a hold an earlier release wrote kept a step's
// wait) gets its attestation wait back from the settle that finds no task verifying, as a running
// task does, and stays stopped; the release of its stop makes it running at that wait, and the
// next settle rejoins it, as the verifying held back. The fault it catches is a release that
// writes no wait on a stopped task: its stop's release then leaves it running with no wait at a
// failed row, and no settle rejoins it. The control is the same task running: the release and the
// rejoin come in one settle. (The failed-claim hold this test first used is gone; the owner's stop
// is the one stand that still keeps a task out of its step.)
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

	released.Tasks[1].State = TaskRunning // its stop's release (record's ReleaseTask)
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
