package classify

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func reportedCandidate(head string, generation int64, conclusion string) SettlementCandidate {
	group := "failed"
	if conclusion == "success" {
		group = "passed"
	} else if conclusion == "cancelled" {
		group = "cancelled"
	}
	snapshot := fmt.Sprintf("%s-%d", head, generation)
	return SettlementCandidate{Head: head, Generation: generation, Snapshot: snapshot,
		CheckRuns: []record.AttemptRun{{Name: "test", ID: 102}},
		Report: &record.CheckRunReport{Head: head, Generation: generation, Snapshot: snapshot, Details: []record.CheckRunDetail{
			{Name: "test", ID: 101, Status: "completed", Conclusion: conclusion, Group: record.CheckRunGroup(group), Disposition: "current",
				AppID: 15368, CheckSuiteID: "501", Workflow: "experiment-tests", WorkflowPath: ".github/workflows/experiment-tests.yaml",
				WorkflowEvent: "pull_request", WorkflowRunID: "701"},
			{Name: "test", ID: 102, Status: "completed", Conclusion: "success", Group: "passed", Disposition: "current",
				AppID: 15368, CheckSuiteID: "502", Workflow: "grade-tests", WorkflowPath: ".github/workflows/grade-tests.yaml",
				WorkflowEvent: "pull_request", WorkflowRunID: "702"},
		}}}
}

func restartedReport(t *testing.T, pr record.PullRequest) record.PullRequest {
	t.Helper()
	settled := pr.SettledHeads
	var runSettled []record.Settlement
	if pr.Run != nil {
		runSettled = pr.Run.Settled
	}
	encoded, err := json.Marshal(pr)
	if err != nil {
		t.Fatal(err)
	}
	var restarted record.PullRequest
	if err := json.Unmarshal(encoded, &restarted); err != nil {
		t.Fatal(err)
	}
	restarted.SettledHeads = storedSettled(settled)
	if restarted.Run != nil {
		restarted.Run.Settled = storedSettled(runSettled)
	}
	return restarted
}

func TestRunReportFollowsAcceptedSettlementVersion(t *testing.T) {
	t.Parallel()
	first := reportedCandidate("head", 2, "failure")
	pr, applied := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, first)
	if !applied || !reflect.DeepEqual(pr.Report, first.Report) || len(pr.Failing) != 0 {
		t.Fatalf("first settlement applied %t with report %+v and policy failures %v, want the detailed failure without changing the legacy policy", applied, pr.Report, pr.Failing)
	}
	for _, tc := range []struct {
		name string
		in   SettlementCandidate
	}{
		{"stale generation", reportedCandidate("head", 1, "success")},
		{"conflicting snapshot", func() SettlementCandidate {
			in := reportedCandidate("head", 2, "success")
			in.Snapshot = "other"
			return in
		}()},
		{"another head", reportedCandidate("superseded", 99, "success")},
		{"older fence with new status", func() SettlementCandidate {
			in := reportedCandidate("head", 1, "success")
			in.Statuses = []record.CommitStatus{statusOf("deploy", record.CommitStatusSuccess, 1)}
			return in
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := ApplyCheckSettlement(restartedReport(t, pr), tc.in)
			if !reflect.DeepEqual(got.Report, first.Report) {
				t.Fatalf("report after %s = %+v, want generation 2's failure %+v", tc.name, got.Report, first.Report)
			}
		})
	}
	legacy := first
	legacy.Generation, legacy.Snapshot, legacy.Report = 3, "head-3", nil
	pr, applied = ApplyCheckSettlement(restartedReport(t, pr), legacy)
	if !applied || pr.Report == nil || !pr.Report.Unknown || len(pr.Report.Details) != 0 || pr.Report.Head != "head" ||
		pr.Report.Generation != 3 || pr.Report.Snapshot != "head-3" {
		t.Fatalf("newer legacy-only settlement applied %t with report %+v, want unknown at generation 3 without obsolete details", applied, pr.Report)
	}
	pr = restartedReport(t, pr)
	if len(pr.SettledHeads) != 1 || !reflect.DeepEqual(pr.SettledHeads[0].Report, pr.Report) {
		t.Fatalf("remembered heads = %+v, want the unknown generation 3 report", pr.SettledHeads)
	}
	pr, _ = ApplyCheckSettlement(pr, first)
	if pr.Report == nil || !pr.Report.Unknown || pr.Report.Generation != 3 {
		t.Fatalf("redelivered old details restored %+v, want generation 3 unknown", pr.Report)
	}
}

func TestRunReportSurvivesRestartAndLatePushReplay(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	start := record.PullRequest{HeadSHA: "h1"}
	first := reportedCandidate("h1", 1, "failure")
	pr, _ := ApplyCheckSettlement(start, first)
	pr = AdvancePullRequestHead(pr, Arrival{Before: "h1", Sender: dev}, "h2")
	if pr.Run == nil {
		t.Fatal("the unchained head move holds no replay run")
	}
	second := reportedCandidate("h2", 2, "cancelled")
	pr, _ = ApplyCheckSettlement(pr, second)
	pr = restartedReport(t, pr)
	if pr.Run == nil || len(pr.Run.Steps) != 2 || pr.Run.Steps[1].Settlement == nil ||
		!reflect.DeepEqual(pr.Run.Steps[1].Settlement.Report, second.Report) || !reflect.DeepEqual(pr.Run.Anchor.Report, first.Report) {
		t.Fatalf("restarted replay run = %+v, want the first report on its anchor and the second on its settlement step", pr.Run)
	}
	pr = ApplyPush(pr, record.ClassifiedPush{Before: "h1", SHA: "h2", Sender: dev})
	if pr.Run != nil || !reflect.DeepEqual(pr.Report, second.Report) {
		t.Fatalf("after late push replay, run %+v and report %+v, want h2's cancelled report and a closed run", pr.Run, pr.Report)
	}
	pr = restartedReport(t, Reopen(pr, "h2"))
	if pr.Report != nil || pr.CheckedHead != "" {
		t.Fatalf("reopen kept report %+v at %q, want no report attached to an unsettled head", pr.Report, pr.CheckedHead)
	}
	pr, applied := ApplyCheckSettlement(pr, second)
	if !applied || !reflect.DeepEqual(pr.Report, second.Report) {
		t.Fatalf("reopen restoration applied %t with %+v, want the remembered h2 report", applied, pr.Report)
	}
}

func runStandings(report *record.CheckRunReport) map[int64]string {
	runs := map[int64]string{}
	if report != nil && !report.Unknown {
		for _, run := range report.Details {
			runs[run.ID] = string(run.Disposition) + " " + string(run.Group)
		}
	}
	return runs
}

func TestASettlementThatLosesHeldRunsHidesNoFailure(t *testing.T) {
	t.Parallel()
	for _, outcome := range []struct{ conclusion, group string }{{"failure", "failed"}, {"cancelled", "cancelled"}} {
		t.Run("a new "+outcome.conclusion+" beside a held check it leaves out", func(t *testing.T) {
			held := reportedCandidate("head", 9, "success")
			held.CheckRuns = append(held.CheckRuns, record.AttemptRun{Name: "build", ID: 100, Conclusion: record.RunFailed, GitHubConclusion: "failure"})
			held.Failing = []string{"build"}
			held.Report.Details = append(held.Report.Details, record.CheckRunDetail{Name: "build", ID: 100, Status: "completed", Conclusion: "failure",
				Group: "failed", Disposition: "current", AppID: 57789})
			pr, _ := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, held)
			in := reportedCandidate("head", 1, outcome.conclusion)
			in.CheckRuns = []record.AttemptRun{{Name: "test", ID: 206}}
			for i, id := range []int64{205, 206} {
				in.Report.Details[i].ID, in.Report.Details[i].RunAttempt = id, 2
			}
			in.Report.Superseded = []int64{101, 102}
			want := map[int64]string{100: "unresolved failed", 205: "current " + outcome.group, 206: "current passed"}
			for range 2 {
				got, _ := ApplyCheckSettlement(restartedReport(t, pr), in)
				if runs := runStandings(got.Report); !reflect.DeepEqual(runs, want) || !reflect.DeepEqual(got.Failing, []string{"build"}) {
					t.Fatalf("the report holds %v with policy failures %v, want %v beside build", runs, got.Failing, want)
				}
				pr, in.Generation, in.Snapshot = got, in.Generation+1, in.Snapshot+"+"
				in.Report.Generation, in.Report.Snapshot = in.Generation, in.Snapshot
			}
		})
		t.Run("the held "+outcome.conclusion+" of a check it names", func(t *testing.T) {
			pr, _ := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, reportedCandidate("head", 9, outcome.conclusion))
			in := reportedCandidate("head", 1, "success")
			in.CheckRuns, in.Report.Details = []record.AttemptRun{{Name: "test", ID: 206}}, in.Report.Details[1:]
			in.Report.Details[0].ID, in.Report.Details[0].RunAttempt, in.Report.Superseded = 206, 2, []int64{102}
			got, _ := ApplyCheckSettlement(restartedReport(t, pr), in)
			want := map[int64]string{101: "unresolved " + outcome.group, 206: "current passed"}
			if runs := runStandings(got.Report); !reflect.DeepEqual(runs, want) {
				t.Fatalf("the report holds %v, want %v", runs, want)
			}
			whole := reportedCandidate("head", 3, outcome.conclusion)
			whole.CheckRuns, whole.Report.Details[1] = in.CheckRuns, in.Report.Details[0]
			got, _ = ApplyCheckSettlement(restartedReport(t, got), whole)
			want[101] = "current " + outcome.group
			if runs := runStandings(got.Report); !reflect.DeepEqual(runs, want) || got.Report.Incomplete() {
				t.Fatalf("a settlement that lists run 101 again leaves %v, want %v", runs, want)
			}
		})
	}
}

func TestAHeldRunEndsOnlyByAnIDTheSettlementGives(t *testing.T) {
	t.Parallel()
	passed := record.CheckRunDetail{Name: "test", ID: 205, Status: "completed", Conclusion: "success", Group: "passed", Disposition: "current", AppID: 15368,
		CheckSuiteID: "501", WorkflowPath: ".github/workflows/experiment-tests.yaml", WorkflowEvent: "pull_request", WorkflowRunID: "701", RunAttempt: 2}
	relisted := passed
	relisted.ID, relisted.RunAttempt = 101, 0
	for _, tc := range []struct {
		name       string
		listed     []record.CheckRunDetail
		superseded []int64
		runs       []record.AttemptRun
		concluded  []record.AttemptRun
		want       string
	}{
		{name: "named as superseded", listed: []record.CheckRunDetail{passed}, superseded: []int64{99, 101}},
		{name: "listed again", listed: []record.CheckRunDetail{relisted}, want: "current passed"},
		{name: "beside a later attempt of its suite", listed: []record.CheckRunDetail{passed}, want: "unresolved failed"},
		{name: "beside another superseded run", listed: []record.CheckRunDetail{passed}, superseded: []int64{102}, want: "unresolved failed"},
		{name: "named only by check_runs", listed: []record.CheckRunDetail{passed}, runs: []record.AttemptRun{{Name: "test", ID: 101}}, want: "unresolved failed"},
		{name: "named only by concluded_runs", listed: []record.CheckRunDetail{passed},
			runs:      []record.AttemptRun{{Name: "test", ID: 206, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"}},
			concluded: []record.AttemptRun{{Name: "test", ID: 101, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}, want: "unresolved failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := reportedCandidate("head", 1, "failure")
			held.CheckRuns, held.Report.Details = []record.AttemptRun{{Name: "test", ID: 101}}, held.Report.Details[:1]
			pr, _ := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, held)
			in := reportedCandidate("head", 2, "success")
			in.CheckRuns, in.Concluded, in.Report.Details, in.Report.Superseded = []record.AttemptRun{{Name: "test", ID: 205}}, tc.concluded, tc.listed, tc.superseded
			if tc.runs != nil {
				in.CheckRuns = tc.runs
			}
			got, applied := ApplyCheckSettlement(restartedReport(t, pr), in)
			if standing := runStandings(got.Report)[101]; !applied || standing != tc.want || got.Report.Incomplete() != (tc.want == "unresolved failed") {
				t.Fatalf("applied %t; run 101 stands as %q, want %q; report %+v", applied, standing, tc.want, got.Report)
			}
			again := in
			again.Generation, again.Snapshot, again.Report = 3, "head-3", in.Report.Clone()
			again.Report.Superseded = []int64{101}
			again.Report.Details = []record.CheckRunDetail{passed}
			if got, _ = ApplyCheckSettlement(restartedReport(t, got), again); !reflect.DeepEqual(runStandings(got.Report), map[int64]string{205: "current passed"}) {
				t.Fatalf("once the listener names run 101 as superseded the report holds %v, want run 205 alone", runStandings(got.Report))
			}
		})
	}
}

func TestAHeldReportOfUnknownRunsKeepsTheFailureASkippedRunHides(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{HeadSHA: "head", CheckedHead: "head", Generation: 1, Snapshot: "head-1", Failing: []string{"deploy"},
		CheckRuns: []record.AttemptRun{{Name: "deploy", ID: 102, Head: "head", Conclusion: record.RunSkipped, GitHubConclusion: "skipped", AppID: 15368,
			Verdict: record.RunVerdict{ID: 101, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}}}
	in := reportedCandidate("head", 2, "success")
	in.CheckRuns, in.Report.Details = []record.AttemptRun{{Name: "test", ID: 205}}, in.Report.Details[1:]
	in.Report.Details[0].ID = 205
	got, _ := ApplyCheckSettlement(restartedReport(t, pr), in)
	if standing := runStandings(got.Report)[101]; standing != "unresolved failed" {
		t.Fatalf("the held failure 101 below the skipped run 102 is %q; report %+v", standing, got.Report)
	}
}

func TestAnOutcomeKnownByNameAloneQualifiesEveryLaterReport(t *testing.T) {
	t.Parallel()
	legacy := reportedCandidate("head", 1, "success")
	legacy.Failing, legacy.Cancelled, legacy.Report = []string{"deploy"}, []string{"audit"}, nil
	pr, _ := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, legacy)
	in := reportedCandidate("head", 2, "success")
	in.CheckRuns = append(in.CheckRuns, record.AttemptRun{Name: "deploy", ID: 300})
	in.Report.Details = append(in.Report.Details, record.CheckRunDetail{Name: "deploy", ID: 300, Status: "completed", Conclusion: "success",
		Group: "passed", Disposition: "current", AppID: 57789})
	want := []record.NamedOutcome{{Name: "audit", Conclusion: record.RunCancelled}, {Name: "deploy", Conclusion: record.RunFailed}}
	for generation := int64(2); generation < 4; generation++ {
		in.Generation, in.Report.Generation = generation, generation
		in.Snapshot = "head-" + strconv.FormatInt(generation, 10)
		in.Report.Snapshot = in.Snapshot
		pr, _ = ApplyCheckSettlement(restartedReport(t, pr), in)
		if pr.CurrentReport() == nil || !reflect.DeepEqual(pr.Report.NamedOnly, want) || !pr.Report.Incomplete() || len(pr.Report.Details) != 3 {
			t.Fatalf("generation %d reports %+v, want %v beside its three listed runs", generation, pr.Report, want)
		}
	}
	fresh := reportedCandidate("head", 1, "success")
	fresh.Failing = []string{"deploy"}
	if first, _ := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, fresh); first.CurrentReport() == nil || !first.Report.Incomplete() ||
		!reflect.DeepEqual(first.Report.NamedOnly, []record.NamedOutcome{{Name: "deploy", Conclusion: record.RunFailed}}) {
		t.Fatalf("a settlement whose own failure has no run id reports %+v, want deploy's failure by name", first.Report)
	}
	legacy.Generation, legacy.Snapshot, legacy.CheckRuns = 9, "head-9", in.CheckRuns
	if pr, _ = ApplyCheckSettlement(pr, legacy); !pr.Report.Unknown || len(pr.Report.Details) != 0 || len(pr.Report.NamedOnly) != 0 {
		t.Fatalf("a settlement with no details left %+v, want an unknown report that keeps nothing", pr.Report)
	}
}

func TestRunReportDetailOnlyChangeIsNews(t *testing.T) {
	t.Parallel()
	first, second := reportedCandidate("head", 1, "failure"), reportedCandidate("head", 2, "cancelled")
	pr, _ := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, first)
	got, applied := ApplyCheckSettlement(pr, second)
	if !applied || !JudgementChanged(pr, got) || !reflect.DeepEqual(got.Report, second.Report) || !reflect.DeepEqual(pr.CheckRuns, got.CheckRuns) {
		t.Fatalf("detail-only settlement applied %t, report %+v, policy runs %+v, want the cancellation as news with the unchanged policy fence", applied, got.Report, got.CheckRuns)
	}
	if _, duplicate := ApplyCheckSettlement(got, second); duplicate {
		t.Fatal("unchanged redelivery was accepted as news")
	}
	relabelled := got
	relabelled.Report = got.Report.Clone()
	relabelled.Report.Details[0].Conclusion = "failure"
	if !JudgementChanged(got, relabelled) || JudgementChanged(got, got) {
		t.Fatal("a judgement that differs in its run report alone must read as changed, and an equal one must not")
	}
}
