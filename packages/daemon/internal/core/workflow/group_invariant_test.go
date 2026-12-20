package workflow

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// gateHoldsNoTakenReport is the invariant the settle's group clause rests on: a task standing at a
// group of joined steps that waits for attestation has no member's report taken, since only the
// group's own decision (passGroup, returnGroup) holds it at the gate, and each clears the reports it
// took first. A task in a group that has not decided therefore never waits for attestation, and the
// settle, which moves only a task that waits for attestation, moves none of its members. It answers
// the first task that breaks it, nil for none.
func gateHoldsNoTakenReport(s State) error {
	for _, t := range s.Tasks {
		if grouped(t) && t.Wait == WaitAttestation && len(t.GroupTaken) > 0 {
			return fmt.Errorf("task %s waits for attestation at its group with the reports %+v taken", t.ID, t.GroupTaken)
		}
	}
	return nil
}

// mergingGroup is LEG-7 on an attesting plan of one task, m, whose line merges and joins a critic
// and its attesting tester after its implementer: m implemented at m1, a read of m1 stands, and m
// stands at its group, both members running on their first entries.
func mergingGroup() State {
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "m1", Number: 12, Task: "m"},
		MovedAt:     100,
		Tasks: []Task{{ID: "m", Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: StepPhase, Role: trCritic, Claim: trClaim, Type: TypeReview},
			{Phase: Testing, Role: Tester, Claim: cTester, Attests: true, Together: true},
			{Phase: Retro, Role: Implementer, Claim: cImplementer},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		}, At: 2, State: TaskRunning, PassedHead: "m1", JoinedHead: "m1", JoinedInputs: []Input{{Key: "head:m", Head: "m1"}},
			ReadComparedKnown: true, PullState: PullRequestOpen, PullHead: "m1"}},
		Runs: []Run{
			{Task: "m", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
			{Task: "m", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Given: true},
			{Task: "m", Place: 3, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		},
		OpenRuns: []OpenRun{
			{Task: "m", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Generation: 3},
			{Task: "m", Place: 3, Role: Tester, Claim: cTester, Entry: 1, Generation: 3},
		},
	}
}

// Driven through its members' reports, a group never holds its task at the attestation gate with a
// member's report taken: the critic's pass is taken while the task waits for nothing, and the
// tester's pass decides the group, which takes back every report before its pass of the last step
// holds the task at the merge's gate. The attesting critic's failure of an input does the same on the
// way back (the group's return holds the attester for attestation with no report taken). A member's
// report sent again while its group's decision waits at the gate is no report of an undecided group:
// the group takes nothing.
//
// Each report is delivered as the route and the runner deliver it: serving the claim's open run
// where one is open (servingOf), then the fact's settle. The control is a state with the fault
// planted, a member's report taken while its task waits for attestation at the group: the invariant
// names it, so the check is one that can fail.
func TestAGroupAtTheAttestationGateHoldsNoTakenReport(t *testing.T) {
	t.Parallel()
	check := func(when string, s State) {
		t.Helper()
		if err := gateHoldsNoTakenReport(s); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
	}
	deliver := func(s State, at core.Time, r Report) State {
		r.Serving = servingOf(s, r.Claim)
		s, _ = Step(s, NewReport(at, r))
		s, _ = Step(s, NewSettle(at+1))
		return s
	}
	critic := Report{Key: "m-critic", Claim: trClaim, Role: trCritic, Task: "m", Generation: 3, Entry: 1, Commit: "m1",
		Verdict: VerdictPass, Summary: "passes"}
	s := mergingGroup()
	check("before any report", s)
	s = deliver(s, 200, critic)
	check("after the critic's pass", s)
	tester := mergingTesterPass(s)
	s = deliver(s, 300, tester)
	check("after the tester's pass", s)
	if m := s.Tasks[0]; m.Wait != WaitAttestation || m.At != 3 {
		t.Fatalf("m after its group passed = %+v, want it held at the merge's gate at its last member", m)
	}
	again := tester
	again.Key = "m-pass-again"
	s = deliver(s, 350, again)
	check("after the tester's report sent again while its group's pass waits at the gate", s)

	attest := with(attesting(), func(s *State) {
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
	attest = deliver(attest, 200, cReport(nil))
	check("after the attester's tester passed", attest)
	criticFails := cReport(func(r *Report) {
		cFail(r)
		r.Key, r.Claim, r.Role, r.FailedTasks = "critic-fail", trClaim, trCritic, []string{"a"}
		r.Body, r.Record, r.Version = "", "", 0
		r.Read.Position = 2
	})
	attest = deliver(attest, 300, criticFails)
	check("after the attester's critic failed a", attest)
	testerAgain := cReport(func(r *Report) { r.Key = "c-pass-again" })
	attest = deliver(attest, 350, testerAgain)
	check("after the attester's tester's report sent again while its group's return waits for attestation", attest)

	// A member that attests nothing sends its report again in the same fact the group's return was
	// decided in, before the fact's settle ends its run: the route on which the report is not
	// refused for its attestation (returnTaken), so only the group's own rule keeps the invariant.
	held := returnHeldGroup(t)
	check("after the group's return was held for attestation", held)
	held, _ = Step(held, NewReport(400, unattestedTesterPass("tester-pass-again")))
	check("after the tester's report sent again in the same fact as its group's held return", held)

	planted := with(mergingGroup(), func(s *State) {
		s.Tasks[0].Wait = WaitAttestation
		s.Tasks[0].GroupTaken = []TakenReport{{Place: 2}}
	})
	if err := gateHoldsNoTakenReport(planted); err == nil {
		t.Fatal("the invariant passed a task held at the gate with a member's report taken: the check cannot fail")
	}
}

// A task whose group decided and now waits at the merge's attestation gate, its own work attested,
// is moved on by the next settle, in that fact, as any task held at the gate is: the group's
// decision is made, and nothing of the group holds the task back.
func TestADecidedGroupWaitingForAttestationMovesOnInTheSettle(t *testing.T) {
	t.Parallel()
	start := with(mergingGroup(), func(s *State) {
		s.Tasks[0].At, s.Tasks[0].Wait = 3, WaitAttestation
		s.Rows = []Row{
			{Task: "m", Place: 2, Role: trCritic, Claim: trClaim, Commit: "m1", Verdict: VerdictPass, Summary: "passes", Completed: 200},
			{Task: "m", Place: 3, Role: Tester, Claim: cTester, Commit: "m1", Verdict: VerdictPass, Summary: "tests pass",
				Record: "rec-m", Version: 1, Report: testBody, Session: "s-tester", Completed: 300},
		}
		s.Evidence = []Attestation{{Task: "m", Attester: "m", Position: 3, Entry: 1, SourceHead: "m1", ReadHead: "m1", Verdict: VerdictPass, Report: "rec-m"}}
		s.OpenRuns = nil
	})
	after, effects := Step(start, NewSettle(400))
	if m := after.Tasks[0]; m.Wait != "" || m.At != 4 || m.State != TaskRunning {
		t.Fatalf("m after the settle = %+v (effects %s), want it moved on into its retro, its group's pass attested", m, encoded(effects))
	}
}
