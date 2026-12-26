package classify

import (
	"encoding/json"
	"fmt"
	"reflect"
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
				AppID: 15368, CheckSuiteID: "501", Workflow: "experiment-tests", WorkflowRunID: "701"},
			{Name: "test", ID: 102, Status: "completed", Conclusion: "success", Group: "passed", Disposition: "current",
				AppID: 15368, CheckSuiteID: "502", Workflow: "grade-tests", WorkflowRunID: "702"},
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
	restarted.SettledHeads = storedSettled(t, settled)
	if restarted.Run != nil {
		restarted.Run.Settled = storedSettled(t, runSettled)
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
}
