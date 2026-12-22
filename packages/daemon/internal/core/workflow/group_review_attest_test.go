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

func TestAJoinedReviewersLateReportReachesReturnedInputs(t *testing.T) {
	t.Parallel()
	const rejection = "fix both inputs"
	s := attesting()
	s.PullRequest.Repo = "acme/widgets"
	c := &s.Tasks[2]
	c.JoinedHead, c.JoinedInputs = "c1", slices.Clone(bothInputs)
	c.Line = append(c.Line, LineStep{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Type: TypeReview, Attests: true, Together: true})
	s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true})
	s.OpenRuns = []OpenRun{
		{Generation: 3, Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1},
		{Generation: 3, Task: "c", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1},
	}
	// The GitHub event has recorded the review and the inputs it failed before settling the group.
	c.GroupTaken = []int64{2}
	s.Rows = []Row{{Task: "c", Place: 2, Role: Reviewer, Decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Body: rejection}}}
	s.Evidence = []Attestation{
		{Task: "a", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: VerdictFail},
		{Task: "b", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "b1", ReadHead: "c1", Verdict: VerdictFail},
	}
	s, _ = Step(s, NewPullRequest(150, PullRequestEvent{Task: "c", PullRequest: s.PullRequest}))
	s, effects := Step(s, NewReport(200, cReport(nil)))
	if a, b, c := s.Tasks[0], s.Tasks[1], s.Tasks[2]; a.Pass != 1 || b.Pass != 1 || c.At != 1 || c.Wait != WaitAttestation {
		t.Fatalf("the joined rejection did not return both inputs and hold c: tasks %+v, effects %s", s.Tasks, encoded(effects))
	}

	review := reviewerReport()
	review.Task, review.Commit = "c", "c1"
	review.FailedTasks = []string{"a", "b"}
	next, effects := Step(s, NewReport(300, review))
	var told []LateReview
	var recorded []StepRecord
	for _, e := range effects {
		switch e.Kind {
		case EffectLateReview:
			told = append(told, e.Late)
		case EffectReportStep:
			recorded = append(recorded, e.Step)
		case EffectRefuse:
			t.Fatalf("the late reviewer was refused: %+v", e.Refuse)
		}
	}
	if len(told) != 2 {
		t.Fatalf("late review told %+v, want the report sent to both implementers", told)
	}
	for i, want := range []struct{ task, claim string }{{"a", cImplA}, {"b", cImplB}} {
		got := told[i]
		if got.Task != want.task || got.Claim != want.claim || got.Role != Implementer || got.Reviewed != "c" ||
			got.ReviewHead != "c1" || got.ReviewBody != rejection || got.Report.Body != review.Body {
			t.Errorf("late review told %+v, want the report and rejection sent to %s on %s", got, want.claim, want.task)
		}
	}
	wantStep := StepRecord{Task: "c", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1, Record: review.Record}
	if !slices.Equal(recorded, []StepRecord{wantStep}) {
		t.Errorf("report recorded on %+v, want %+v", recorded, wantStep)
	}
	if row := rowAt(next.Rows, "c", 2, Reviewer); row.Record != review.Record || row.Report != review.Body || row.Completed != 300 {
		t.Errorf("reviewer's row = %+v, want the late report recorded at the reviewer member", row)
	}
	if !slices.ContainsFunc(next.Applied, func(a Applied) bool { return a.Key == review.Key }) ||
		next.Tasks[2].At != 1 || next.Tasks[2].Wait != WaitAttestation {
		t.Errorf("late report changed where the attesting task stands or failed to spend its key: %+v, applied %+v", next.Tasks[2], next.Applied)
	}
}
