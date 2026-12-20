package workflow

import "testing"

// A member that is no reviewer and whose phase writes no verdict, the planner or the implementer,
// passes for its group when it completes with no fail (R25: the task returns only where one of the
// steps it joins failed). Task a: a lint step, then a checker and the member joined; both reported
// at h2, the checker its pass and the member its completion, which carries no verdict. The settle
// moves a on past its group, with no return.
//
// The fault it catches is a pass read as a pass verdict alone (its control: `row.Verdict ==
// VerdictPass` in place of rowPasses in readMember), under which the member's completion fails its
// group and a returns.
func TestAJoinedCompletionWithNoVerdictPassesForItsGroup(t *testing.T) {
	t.Parallel()
	for _, member := range []LineStep{
		{Phase: Planning, Role: Planner, Claim: "LEG-7/planner", Type: TypePlanning},
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation},
	} {
		t.Run(member.Role, func(t *testing.T) {
			t.Parallel()
			member.Together = true
			s := State{
				Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
				PullRequest: PullRequest{State: PullRequestOpen, Head: "h2", Number: 12, Task: "a"},
				Tasks: []Task{{ID: "a", Line: []LineStep{
					{Phase: StepPhase, Role: "lint", Claim: "LEG-7/lint", Type: TypeReview},
					{Phase: StepPhase, Role: "checker", Claim: "LEG-7/checker", Type: TypeReview},
					member,
				}, At: 2, State: TaskRunning, GroupTaken: []int64{2, 3}, PullState: PullRequestOpen, PullHead: "h2"}},
				Rows: []Row{
					{Task: "a", Place: 2, Role: "checker", Claim: "LEG-7/checker", Commit: "h2", Verdict: VerdictPass, Summary: "passes",
						Completed: 300},
					{Task: "a", Place: 3, Role: member.Role, Claim: member.Claim, Commit: "h2", Summary: "done", Completed: 310},
				},
			}
			st := &stepping{s: s, at: 400}
			if m := st.readMember(s.Tasks[0], 3); !m.passed {
				t.Fatalf("the %s's completion with no verdict read as %+v, want a pass for its group", member.Role, m)
			}
			st.settleGroup(0)
			if a := st.s.Tasks[0]; a.Pass != 0 || a.State == TaskRunning {
				t.Fatalf("a after its group's settle = %+v (effects %s), want it moved on past its group with no return: each joined step passed",
					a, encoded(st.effects))
			}
		})
	}
}
