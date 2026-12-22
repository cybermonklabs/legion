package workflow

import (
	"slices"
	"testing"
)

// decidedGroupLine is c's line in returnHeldGroup: a tester that attests nothing, joined by an
// attesting critic.
var decidedGroupLine = []LineStep{
	{Phase: Testing, Role: Tester, Claim: cTester},
	{Phase: StepPhase, Role: trCritic, Claim: trClaim, Attests: true, Type: TypeReview, Together: true},
}

// decidedGroupState is LEG-7 on an attesting plan whose attester c stands at decidedGroupLine's
// group, both members running on their first entries, its join current: joined at its own head c1
// with the heads a and b passed at (bothInputs), so no member's report rejoins it.
func decidedGroupState() State {
	return with(attesting(), func(s *State) {
		s.Tasks[2].Line = slices.Clone(decidedGroupLine)
		s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", slices.Clone(bothInputs)
		s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Given: true})
		s.OpenRuns = []OpenRun{
			{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Generation: 3},
			{Task: "c", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Generation: 3},
		}
	})
}

// unattestedTesterPass is c's tester's pass of c1 under key, which attests nothing.
func unattestedTesterPass(key string) Report {
	return cReport(func(r *Report) { r.Key, r.Read = key, AttestationRead{} })
}

// criticFailsA is c's attesting critic's failure of input a.
func criticFailsA(key string) Report {
	return cReport(func(r *Report) {
		cFail(r)
		r.Key, r.Claim, r.Role, r.FailedTasks = key, trClaim, trCritic, []string{"a"}
		r.Body, r.Record, r.Version = "", "", 0
		r.Read.Position = 2
	})
}

// returnHeldGroup is decidedGroupState after the tester's pass is taken and the critic's failure of
// input a decides the group, whose return holds c for attestation at its first member
// (returnGroupAttested). The fact's settle has not run, so both member runs are still open.
func returnHeldGroup(t *testing.T) State {
	t.Helper()
	s, effects := Step(decidedGroupState(), NewReport(200, unattestedTesterPass("tester-pass")))
	if c := s.Tasks[2]; !slices.Equal(c.GroupTaken, []int64{1}) {
		t.Fatalf("c after its tester's pass = %+v (effects %s), want the tester's report taken", c, encoded(effects))
	}
	s, effects = Step(s, NewReport(300, criticFailsA("critic-fail")))
	if c := s.Tasks[2]; c.Wait != WaitAttestation || c.At != 1 || c.GroupTaken != nil {
		t.Fatalf("c after its critic failed a = %+v (effects %s), want its group's return held for attestation at its first member", c, encoded(effects))
	}
	return s
}
