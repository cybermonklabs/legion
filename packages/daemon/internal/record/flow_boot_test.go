package record

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestFlowBootFindsLegacyEvidenceOnlyInTheSelectedMergingTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second PullRequestState
		want   []string
	}{
		{name: "another merging task delivered before the flow record", second: PullRequestMerged, want: []string{"acme/widgets"}},
		{name: "only the task that opts out has another old merge", second: PullRequestOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st, records := t.Context(), migratedStore(t), NewStore()
			issue := closedIssueFixture("ACME-301", 3)
			boot := time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)
			began, delivered := boot.Add(-2*time.Hour), boot.Add(-time.Hour)
			branchA, branchB, branchC := claim.IssueBranch(issue.Key), claim.TaskBranch(issue.Key, "b"), claim.TaskBranch(issue.Key, "c")
			inTx(t, st, func(tx pgx.Tx) {
				must(t, writeIssue(ctx, tx, records, issue))
				putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: PlanSourceDefault, GivenAt: began},
					[]PlanTask{
						{Issue: issue.Key, Generation: issue.Generation, Task: "a", Branch: branchA, Merges: true, State: TaskDone},
						{Issue: issue.Key, Generation: issue.Generation, Task: "b", Branch: branchB, Merges: true, State: TaskRunning},
						{Issue: issue.Key, Generation: issue.Generation, Task: "c", Branch: branchC, DoesNotMerge: true, State: TaskDone},
					}, nil)
				merged := PullRequest{Issue: issue.Key, Repo: issue.GitHubRepo, Base: "main", Number: 41, Branch: branchA,
					State: PullRequestMerged, HeadSHA: "head-a", MergeSHA: "merge-a", MergedAsOwn: true, MergedAt: delivered, Failing: []string{}}
				second := PullRequest{Issue: issue.Key, Repo: issue.GitHubRepo, Base: "main", Number: 42, Branch: branchB,
					State: tc.second, HeadSHA: "head-b", Failing: []string{}}
				if tc.second == PullRequestMerged {
					second.MergeSHA, second.MergedAsOwn, second.MergedAt = "merge-b", true, began.Add(-time.Hour)
				}
				optedOut := PullRequest{Issue: issue.Key, Repo: issue.GitHubRepo, Base: "main", Number: 43, Branch: branchC,
					State: PullRequestMerged, HeadSHA: "head-c", MergeSHA: "merge-c", MergedAsOwn: true, MergedAt: began.Add(-time.Hour), Failing: []string{}}
				for _, pr := range []PullRequest{merged, second, optedOut} {
					must(t, records.PutPullRequest(ctx, tx, pr))
				}
				must(t, records.OpenFlowRun(ctx, tx, issue, began, "resume", false))
				run, err := records.OpenFlowRunOf(ctx, tx, issue)
				must(t, err)
				if run == nil {
					t.Fatal("no issue flow run to record the first merge")
				}
				must(t, records.ObserveFlowMerge(ctx, tx, issue.Project, merged, delivered))
				wrote, err := records.DeliverFlowRun(ctx, tx, run.ID, issue, merged, delivered, "")
				must(t, err)
				if !wrote {
					t.Fatal("the first merge did not record a delivery")
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.InitFlowBoot(ctx, tx, issue.Project, boot))
			})
			inTx(t, st, func(tx pgx.Tx) {
				got, err := FlowLegacyRepositoriesTx(ctx, tx, issue.Project, boot)
				must(t, err)
				if !slices.Equal(got, tc.want) {
					t.Errorf("repositories with possible uncounted deliveries = %v, want %v", got, tc.want)
				}
				runs, readings, err := records.FlowReadingsTx(ctx, tx, issue.Project, boot, nil)
				must(t, err)
				if len(runs) != 1 || len(readings) != 1 || readings[0].Repo != issue.Repo || readings[0].Delivered != 1 {
					t.Errorf("flows = %+v, readings = %+v; want one run and one delivery on %s", runs, readings, issue.Repo)
				}
			})
		})
	}
}
