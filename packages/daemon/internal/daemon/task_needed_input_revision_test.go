package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// TestATaskThatNeedsAReportStartsOnItsCommitOnlyWhereOriginIsKnownToHaveIt covers a producer that reports a
// commit without a pull request. That commit can exist only in the producer's own checkout, so a dependent in
// a fresh clone would fail to start on it at every retry. The dependent starts on it only where a pull
// request or a check that attests the producer at that commit shows that origin has it.
func TestATaskThatNeedsAReportStartsOnItsCommitOnlyWhereOriginIsKnownToHaveIt(t *testing.T) {
	t.Parallel()
	const repository, commit = "acme/widgets", "8752c452a1b3c4d5e6f708192a3b4c5d6e7f8091"
	producer := func(pull *report.ResultPullRequest) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: "a", TaskKey: "a", Report: &report.Receipt{ID: "report-a", Run: "a", Launch: 1,
			Facts: report.Facts{Commit: commit, PullRequest: pull}}}
	}
	check := dispatch.WorkflowAttempt{ID: "review-a", TaskKey: "review-a", Inputs: []dispatch.WorkflowInput{{Attempt: "a", Attests: true}},
		Report: &report.Receipt{ID: "report-review-a", Run: "review-a", Launch: 1, Facts: report.Facts{Commit: commit, Verdict: "pass"}}}
	dependent := dispatch.WorkflowAttempt{ID: "x", TaskKey: "x", Inputs: []dispatch.WorkflowInput{{Attempt: "a"}}}
	for name, tc := range map[string]struct {
		attempts []dispatch.WorkflowAttempt
		want     string
	}{
		"reported without a pull request, checked by nobody":       {[]dispatch.WorkflowAttempt{producer(nil), dependent}, ""},
		"reported without a pull request, attested at that commit": {[]dispatch.WorkflowAttempt{producer(nil), check, dependent}, commit},
		"reported with a pull request": {[]dispatch.WorkflowAttempt{
			producer(&report.ResultPullRequest{Repository: repository, Number: 7}), dependent}, commit},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			snapshot := dispatch.WorkflowSnapshot{Issue: "TT-1", Repository: new(repository), Attempts: tc.attempts}
			got, err := attestedTaskRevision(snapshot, dependent, repository)
			if err != nil || got != tc.want {
				t.Fatalf("the task that needs a starts on %q (%v), want %q", got, err, tc.want)
			}
		})
	}
}
