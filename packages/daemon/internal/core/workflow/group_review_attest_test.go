package workflow

import (
	"slices"
	"testing"
)

func TestAJoinedReviewersApprovalAttestsEachInputAsASerialReviewersDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		together bool
	}{
		{name: "serial"},
		{name: "joined", together: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := attesting()
			c := &s.Tasks[2]
			c.JoinedHead, c.JoinedInputs = "c1", slices.Clone(bothInputs)
			c.Line = append(c.Line, LineStep{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Type: TypeReview, Attests: true, Together: tc.together})
			s.PullRequest.MergeState = MergeStateClean
			if tc.together {
				s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true})
				s.OpenRuns = []OpenRun{
					{Generation: 3, Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1},
					{Generation: 3, Task: "c", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1},
				}
			}

			s, effects := Step(s, NewReport(200, cReport(nil)))
			if row := rowAt(s.Rows, "c", 1, Tester); row.Record != "rec-c" {
				t.Fatalf("tester report not taken: row %+v, effects %s", row, encoded(effects))
			}
			s.Rows = putRow(s.Rows, Row{Task: "c", Place: 2, Role: Reviewer, Decision: ReviewDecision{State: DecisionApproved, Head: "c1"}})
			review := reviewerReport()
			review.Task, review.Commit = "c", "c1"
			s, effects = Step(s, NewReport(300, review))
			if c := s.Tasks[2]; !stepsPassed(c) {
				t.Fatalf("task c did not pass after both reports: task %+v, effects %s", c, encoded(effects))
			}

			for _, want := range []Attestation{
				{Task: "a", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: VerdictPass, Report: "rec-review"},
				{Task: "b", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "b1", ReadHead: "c1", Verdict: VerdictPass, Report: "rec-review"},
			} {
				got, ok := evidenceOf(s.Evidence, want.Task, want.Attester, want.Position)
				if !ok || got != want {
					t.Errorf("review attestation of %s = %+v, want %+v", want.Task, got, want)
				}
			}
		})
	}
}
