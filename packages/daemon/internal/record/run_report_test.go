package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestRunReportRoundTripsEverySettlementLocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, records := migratedStore(t), NewStore()
	issue := issueFixture("LEGION-208")
	report := &CheckRunReport{Head: "h3", Generation: 4, Snapshot: "h3-4", Details: []CheckRunDetail{
		{Name: "test", ID: 101, Status: "completed", Conclusion: "failure", Group: "failed", Disposition: "unresolved",
			AppID: 15368, CheckSuiteID: "501", Workflow: "experiment-tests", WorkflowRunID: "701", RunAttempt: 2},
		{Name: "test", ID: 102, Status: "completed", Conclusion: "success", Group: "passed", Disposition: "current",
			AppID: 15368, CheckSuiteID: "502", Workflow: "grade-tests", WorkflowRunID: "702"},
	}, Superseded: []int64{91, 92}, NamedOnly: []NamedOutcome{{Name: "deploy", Conclusion: RunFailed}}}
	pr := fencedPullRequest(issue.Key)
	pr.CheckedHead, pr.Generation, pr.Snapshot, pr.Report = "h3", 4, "h3-4", report
	pr.SettledHeads[2].Report = report
	pr.Run.Anchor.Report = &CheckRunReport{Head: "h2", Generation: 2, Snapshot: "h2-2", Unknown: true, Hidden: report.Details[:1]}
	pr.Run.Settled[1].Report = pr.Run.Anchor.Report
	pr.Run.Steps = append(pr.Run.Steps, RunStep{Settlement: &Settlement{Head: "h3", Generation: 4, Snapshot: "h3-4", Report: report}})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr))
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := NewStore().PullRequestOnBranch(ctx, tx, issue.Key, pr.Branch)
		must(t, err)
		if got == nil || !reflect.DeepEqual(got.Report, report) || !reflect.DeepEqual(got.SettledHeads, pr.SettledHeads) ||
			got.Run == nil || !reflect.DeepEqual(got.Run, pr.Run) {
			t.Fatalf("restarted record = %+v, want reports on the pull request, remembered heads, replay anchor and replay step", got)
		}
		var nullable bool
		must(t, tx.QueryRow(ctx, `select is_nullable = 'YES' and column_default is null from information_schema.columns
			where table_schema = current_schema() and table_name = 'pull_requests' and column_name = 'check_run_report'`).Scan(&nullable))
		if !nullable {
			t.Fatal("check_run_report is not nullable without a default, want existing rows unchanged and older named-column readers compatible")
		}
		_, err = tx.Exec(ctx, `update pull_requests set check_run_report = null where repo = $1 and number = $2`, pr.Repo, pr.Number)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.PullRequestOnBranch(ctx, tx, issue.Key, pr.Branch)
		must(t, err)
		if got == nil || got.Report != nil {
			t.Fatalf("SQL null reporting slot reads %+v, want absent report", got)
		}
		got.Report = &CheckRunReport{Head: "h3", Generation: 5, Snapshot: "h3-5", Unknown: true}
		must(t, records.PutPullRequest(ctx, tx, *got))
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.PullRequestOnBranch(ctx, tx, issue.Key, pr.Branch)
		must(t, err)
		if got == nil || got.Report == nil || !got.Report.Unknown || len(got.Report.Details) != 0 || got.Report.Generation != 5 {
			t.Fatalf("unknown report reads %+v, want the generation 5 downgrade without obsolete details", got)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := NewStore().PullRequestOnBranch(ctx, tx, issue.Key, pr.Branch)
		must(t, err)
		if got == nil || got.Report != nil || got.CheckedHead != "" || got.Run != nil {
			t.Fatalf("new generation retained the previous run's reporting state: %+v", got)
		}
	})
}
