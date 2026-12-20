package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// returnHeldGroup is LEG-7 on an attesting plan whose attester c stands at a group of its
// attesting tester and a joined critic that attests nothing, both running: the critic's pass is
// taken, then the tester's failure of input a decides the group, whose return holds c for
// attestation at its first member (returnGroupAttested). The fact's settle has not run, so both
// member runs are still open.
func returnHeldGroup(t *testing.T) State {
	t.Helper()
	s := with(attesting(), func(s *State) {
		s.Tasks[2].Line = []LineStep{
			{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
			{Phase: StepPhase, Role: trCritic, Claim: trClaim, Type: TypeReview, Together: true},
		}
		s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Given: true})
		s.OpenRuns = []OpenRun{
			{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Generation: 3},
			{Task: "c", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Generation: 3},
		}
	})
	s, effects := Step(s, NewReport(200, criticPass("critic-pass")))
	if c := s.Tasks[2]; !slices.Equal(c.GroupTaken, []TakenReport{{Place: 2}}) {
		t.Fatalf("c after its critic's pass = %+v (effects %s), want the critic's report taken", c, encoded(effects))
	}
	testerFails := cReport(func(r *Report) {
		cFail(r)
		r.Key, r.FailedTasks = "tester-fail", []string{"a"}
	})
	s, effects = Step(s, NewReport(300, testerFails))
	if c := s.Tasks[2]; c.Wait != WaitAttestation || c.At != 1 || c.GroupTaken != nil {
		t.Fatalf("c after its tester failed a = %+v (effects %s), want its group's return held for attestation at its first member", c, encoded(effects))
	}
	return s
}

// criticPass is c's critic's pass of c1 under key, serving its open run.
func criticPass(key string) Report {
	return Report{Key: key, Claim: trClaim, Role: trCritic, Task: "c", Generation: 3, Serving: 3, Entry: 1, Commit: "c1",
		Verdict: VerdictPass, Summary: "passes"}
}

// A member's report that arrives in the same fact after its group decided, while the decision
// holds the task at the gate, is refused unspent as a report of a group already decided: the group
// takes nothing, owes no other member a start, and changes no task. The fault it catches,
// returnTaken, is the report read as a member's report of an undecided group, under which the group
// takes the critic's report while its task waits for attestation and owes its tester a start.
//
// Two controls: the attesting tester's report sent again there is refused as before joins,
// ATTESTATION_WAITING (passRefused); and the same critic report before the group decides is taken
// as its member's.
func TestAMemberReportAfterItsGroupDecidedIsRefusedUnspent(t *testing.T) {
	t.Parallel()
	held := returnHeldGroup(t)
	after, effects := Step(held, NewReport(400, criticPass("critic-pass-again")))
	refused := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectRefuse && f.Refuse.Code == "HANDOFF_GROUP_DECIDED" })
	if !refused || !reflect.DeepEqual(after.Tasks, held.Tasks) {
		t.Fatalf("the critic's report sent again at the held group = effects %s, tasks %+v; want HANDOFF_GROUP_DECIDED and no task changed", encoded(effects), after.Tasks)
	}
	if slices.ContainsFunc(after.Applied, func(a Applied) bool { return a.Key == "critic-pass-again" }) {
		t.Fatalf("the refused report's key was spent: %+v", after.Applied)
	}
	if slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectOweTask }) {
		t.Fatalf("the refused report owed a start: %s", encoded(effects))
	}

	again := cReport(func(r *Report) { r.Key = "tester-pass-again" })
	_, effects = Step(held, NewReport(400, again))
	if !slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectRefuse && f.Refuse.Code == "ATTESTATION_WAITING" }) {
		t.Fatalf("the attesting tester's report sent again at the held group = effects %s, want ATTESTATION_WAITING, as before joins", encoded(effects))
	}

	before := with(attesting(), func(s *State) {
		s.Tasks[2].Line = []LineStep{
			{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
			{Phase: StepPhase, Role: trCritic, Claim: trClaim, Type: TypeReview, Together: true},
		}
		s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Given: true})
	})
	taken, effects := Step(before, NewReport(200, criticPass("critic-pass")))
	if c := taken.Tasks[2]; !slices.Equal(c.GroupTaken, []TakenReport{{Place: 2}}) || c.Wait != "" {
		t.Fatalf("c after its critic's pass before the group decided = %+v (effects %s), want it taken as its member's", c, encoded(effects))
	}
}
