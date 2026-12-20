package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// INFRA-3570 rollback check, run at main 7e7470c1 (the release before the verifying wait): what this
// release's settle does with the waits the release after leaves where the way back did not run, its
// merging task m done (its verifying over). t passed with a stale join and waits for the verifying;
// r runs, waits for the verifying in place of its attestation, at a step whose work stands and
// failed. This release reads t's state, not its wait, so it rejoins t, as the release after would:
// that is the control. It reads r's wait, which is not attestation, so it neither rejoins nor moves
// r, whatever settle runs: r is stranded, which is why the way back gives r its attestation wait
// back before this release starts.
func TestTheReleaseBeforeStrandsARunningTaskThatWaitsForAVerifying(t *testing.T) {
	t.Parallel()
	s := State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect", Attests: true, RunningAgentsKnown: true,
		MovedAt: 100,
		Tasks: []Task{
			{ID: "x", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-x", Implements: true,
				Type: TypeImplementation}}, At: 1, State: TaskPassed, PassedHead: "x9", JoinedHead: "x9",
				JoinedInputs: []Input{{Key: "head:x", Head: "x9"}}, ReadComparedKnown: true, ReadCompared: []Input{}},
			{ID: "t", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "LEG-7/reviewer", Attests: true, Type: TypeReview}},
				At: 1, State: TaskPassed, Wait: "verifying", Needs: []string{"x"}, PassedHead: "t1", JoinedHead: "t1",
				JoinedInputs: []Input{{Key: "x", Head: "x1"}}},
			{ID: "r", Line: []LineStep{{Phase: Reviewing, Role: "critic", Claim: "LEG-7/critic", Attests: true, Type: TypeReview}},
				At: 1, State: TaskRunning, Wait: "verifying", Needs: []string{"x"}, JoinedHead: "x9",
				JoinedInputs: []Input{{Key: "x", Head: "x9"}}},
			{ID: "m", Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-m", Implements: true, Type: TypeImplementation},
				{Phase: Merging, Role: Merger, Claim: "LEG-7/merger"}},
				At: 2, State: TaskDone, Needs: []string{"t", "r"}, PassedHead: "m1", JoinedHead: "m1"},
		},
		Rows: []Row{{Task: "r", Place: 1, Role: "critic", Claim: "LEG-7/critic", Commit: "r1", Verdict: VerdictFail, Completed: 300}},
	}
	got := s
	var effects []Effect
	for at := core.Time(400); at <= 600; at += 100 {
		var step []Effect
		got, step = Step(got, NewSettle(at))
		effects = append(effects, step...)
	}
	joined := func(id string) bool {
		return slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == id })
	}
	tt, r := got.Tasks[1], got.Tasks[2]
	t.Logf("after three settles of the release before: t %s waiting for %q (joined %t); r %s waiting for %q (joined %t)",
		tt.State, tt.Wait, joined("t"), r.State, r.Wait, joined("r"))
	if tt.State != TaskRunning || tt.Wait != WaitJoin || !joined("t") {
		t.Errorf("control: t = %+v; want the release before to rejoin the passed task it reads by state", tt)
	}
	if r.State != TaskRunning || r.Wait != "verifying" || joined("r") {
		t.Errorf("r = %+v; want the release before to leave the running task stranded in the verifying wait", r)
	}
}
