package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestJoinedReviewBriefKeepsThePrecedingReportWithoutComparison(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	const prior = "1111111111111111111111111111111111111111"
	const head = "2222222222222222222222222222222222222222"
	const base = "3333333333333333333333333333333333333333"
	const body = "Check the cancellation path on the joined revision."
	attempt := dispatch.WorkflowAttempt{ID: "review-run", Previous: "earlier-attempt", TaskKey: "default/review",
		Definition: dispatch.WorkflowTask{Role: "reviewer"}}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{
		{ID: "earlier-attempt", TaskKey: attempt.TaskKey, Definition: attempt.Definition,
			Report: &report.Receipt{ID: "different-receipt", Run: "earlier-attempt", Facts: report.Facts{Summary: "Another attempt's report."}}},
	}}
	launch := store.SavedTaskLaunch{Issue: issue, Task: "review", Attempt: attempt.ID, Launch: 3}
	confirmed := report.Confirmation{ReviewBase: base,
		Placement: &report.Placement{Repository: "acme/widgets", PullRequest: 70, Revision: head},
		PrecedingReview: &report.Receipt{Issue: issue, ID: "retired-component-review", Run: attempt.ID, Launch: 2,
			Session: "session-preceding-reviewer", Status: report.Historical, Facts: report.Facts{Commit: prior, Body: body}},
	}
	got, err := renderTaskLaunchBrief(snapshot, attempt, launch, confirmed, taskTextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Preceding review report retired-component-review (attempt review-run, launch 2) at revision " + prior,
		body, "Use " + base + " as the base commit for this review.", "review-read diff` reads the recorded pull request range.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("review brief omitted %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "different-receipt") || strings.Contains(got, "review-read diff "+prior) {
		t.Errorf("review brief used another receipt or an unproved incremental comparison:\n%s", got)
	}
}
