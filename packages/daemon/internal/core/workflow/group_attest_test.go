package workflow

import (
	"slices"
	"testing"
)

// The attestation gate holds each member of a group of joined steps at its own place: on an
// attesting plan, a failure of the group's second member that fails an input returns that input's
// work to its implementer and holds the attesting task for attestation, as the failure of a step of
// its own does, though the first member passed and attested both inputs at its own place.
//
// The fault it catches is a group that reads the inputs a failure failed at the task's place, the
// first member's, under which the critic's failure of a is no failure of an input and the task runs
// its group again with a's work standing.
// The same report while a task verifies holds a at its passed step and owes no start to a.
func TestAJoinedMembersFailureReturnsTheInputsItFailed(t *testing.T) {
	t.Parallel()
	start := with(attesting(), func(s *State) {
		s.Tasks[2].Line = []LineStep{
			{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
			{Phase: StepPhase, Role: trCritic, Claim: trClaim, Attests: true, Type: TypeReview, Together: true},
		}
		s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Given: true})
		s.OpenRuns = []OpenRun{
			{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Generation: 3},
			{Task: "c", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Generation: 3},
		}
	})
	afterPass, effects := Step(start, NewReport(200, cReport(nil)))
	if c := afterPass.Tasks[2]; c.State != TaskRunning || c.At != 1 || !slices.Equal(c.GroupTaken, []int64{1}) {
		t.Fatalf("c after its tester's pass = %+v (effects %s), want it running at its group with the tester's report taken", c, encoded(effects))
	}
	fail := cReport(func(r *Report) {
		cFail(r)
		r.Key, r.Claim, r.Role, r.FailedTasks = "critic-fail", trClaim, trCritic, []string{"a"}
		r.Body, r.Record, r.Version = "", "", 0
		r.Read.Position = 2
	})
	t.Run("control without a verifying task", func(t *testing.T) {
		after, effects := Step(afterPass, NewReport(300, fail))
		if a := after.Tasks[0]; a.State != TaskRunning || a.Pass != 1 || a.At != 1 {
			t.Fatalf("input a after the critic's failure of it = %+v (effects %s), want its work back at its implementer", a, encoded(effects))
		}
		if c := after.Tasks[2]; c.Wait != WaitAttestation || c.GroupTaken != nil {
			t.Fatalf("c after its critic failed a = %+v, want it held for attestation with its group's reports released", c)
		}
		if b := after.Tasks[1]; b.State != TaskPassed {
			t.Fatalf("input b after the critic failed a alone = %+v, want it passed still", b)
		}
	})
	t.Run("while a task verifies", func(t *testing.T) {
		held, effects := Step(whileVerifying(afterPass, false, "c"), NewReport(300, fail))
		a, before := held.Tasks[0], afterPass.Tasks[0]
		if a.State != TaskPassed || a.At != before.At || a.Pass != before.Pass ||
			a.Wait != WaitVerifying || slices.Contains(owedTasks(effects), "a") {
			t.Fatalf("input a while m verifies = %+v (effects %s), want it kept at its passed place, waiting for m, with no start owed", a, encoded(effects))
		}
	})
}
