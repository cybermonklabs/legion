package classify

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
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
	sparse := reportedCandidate("h2", 3, "success")
	sparse.CheckRuns, sparse.Report.Details = []record.AttemptRun{{Name: "test", ID: 205}}, sparse.Report.Details[1:]
	sparse.Report.Details[0].ID = 205
	pr, _ = ApplyCheckSettlement(pr, sparse)
	want := map[int64]string{101: "unresolved cancelled", 102: "unresolved passed", 205: "current passed"}
	if !reflect.DeepEqual(runStandings(pr.Report), want) {
		t.Fatalf("a settlement that leaves out h2's runs reports %v, want %v", runStandings(pr.Report), want)
	}
	later := reportedCandidate("h2", 4, "success")
	later.CheckRuns, later.Report.Details = sparse.CheckRuns, slices.Clone(sparse.Report.Details)
	pr, applied = ApplyCheckSettlement(restartedReport(t, Reopen(pr, "h2")), later)
	if !applied || pr.Report.Generation != 4 || !reflect.DeepEqual(runStandings(pr.Report), want) {
		t.Fatalf("a newer settlement after a reopen applied %t reports %v, want h2's runs still unresolved: %v", applied, runStandings(pr.Report), want)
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
		{name: "listed again", listed: []record.CheckRunDetail{relisted}, runs: []record.AttemptRun{{Name: "test", ID: 101}}, want: "current passed"},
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
			again.CheckRuns, again.Concluded, again.Report.Superseded = []record.AttemptRun{{Name: "test", ID: 206}}, nil, []int64{101, 206}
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
	if want := map[int64]string{101: "unresolved failed", 102: "unresolved skipped", 205: "current passed"}; !reflect.DeepEqual(runStandings(got.Report), want) {
		t.Fatalf("beside the held failure 101 below the skipped run 102 the report holds %v, want %v", runStandings(got.Report), want)
	}
}

func TestARunOnlyTheNameLevelFieldsGiveStaysUnresolved(t *testing.T) {
	t.Parallel()
	in := reportedCandidate("head", 1, "success")
	in.CheckRuns = append(in.CheckRuns, record.AttemptRun{Name: "build", ID: 301}, record.AttemptRun{Name: "deploy", ID: 402, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"})
	in.Failing = []string{"build"}
	in.Concluded = []record.AttemptRun{{Name: "deploy", ID: 401, Conclusion: record.RunCancelled, GitHubConclusion: "cancelled"}}
	want := map[int64]string{101: "current passed", 102: "current passed", 301: "unresolved failed", 401: "unresolved cancelled", 402: "unresolved skipped"}
	got, applied := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, in)
	if !applied || !reflect.DeepEqual(runStandings(got.Report), want) || !got.Report.Incomplete() {
		t.Fatalf("applied %t; the report holds %v, want %v", applied, runStandings(got.Report), want)
	}
	in.Report.Superseded = []int64{301, 401, 402}
	if got, _ = ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, in); got.Report.Incomplete() || len(got.Report.Details) != 2 {
		t.Fatalf("with each of them named as superseded the report holds %v, want runs 101 and 102 alone", runStandings(got.Report))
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
	fresh.Failing, fresh.Cancelled = []string{"deploy"}, []string{"audit"}
	if first, _ := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, fresh); first.CurrentReport() == nil || !first.Report.Incomplete() ||
		!reflect.DeepEqual(first.Report.NamedOnly, want) {
		t.Fatalf("a settlement whose own failure and cancellation have no run id reports %+v, want %v by name", first.Report, want)
	}
	legacy.Generation, legacy.Snapshot, legacy.CheckRuns = 9, "head-9", in.CheckRuns
	if pr, _ = ApplyCheckSettlement(pr, legacy); !pr.Report.Unknown || pr.CurrentReport() != nil {
		t.Fatalf("a settlement with no details left %+v, want an unknown report", pr.Report)
	}
	in.Generation, in.Snapshot, in.Report.Generation, in.Report.Snapshot, in.Report.Superseded = 10, "head-10", 10, "head-10", []int64{101}
	in.Report.Details = in.Report.Details[1:]
	if pr, _ = ApplyCheckSettlement(restartedReport(t, pr), in); pr.CurrentReport() == nil || !reflect.DeepEqual(pr.Report.NamedOnly, want) || !pr.Report.Incomplete() {
		t.Fatalf("after an unknown report the next readable one holds %+v, want %v still beside its runs: no run id clears a check known by name alone", pr.Report, want)
	}
}

func TestAnUnknownReportKeepsTheRunsItCannotAccountForOutOfSight(t *testing.T) {
	t.Parallel()
	current := record.CheckRunDetail{Name: "test", ID: 205, Status: "completed", Conclusion: "success", Group: "passed", Disposition: "current", AppID: 15368, CheckSuiteID: "601"}
	generation := int64(0)
	settle := func(pr record.PullRequest, change func(*SettlementCandidate)) record.PullRequest {
		t.Helper()
		generation++
		in := reportedCandidate("head", generation, "failure")
		in.CheckRuns, in.Report.Details = []record.AttemptRun{{Name: "test", ID: 205}}, []record.CheckRunDetail{current}
		change(&in)
		got, applied := ApplyCheckSettlement(restartedReport(t, pr), in)
		if !applied {
			t.Fatalf("generation %d was not applied", generation)
		}
		return got
	}
	sparse := func(*SettlementCandidate) {}
	unknown := func(in *SettlementCandidate) { in.Report.Unknown, in.Report.Details = true, nil }
	start := func() record.PullRequest {
		whole := settle(record.PullRequest{HeadSHA: "head"}, func(in *SettlementCandidate) {
			*in = reportedCandidate("head", generation, "failure")
		})
		return settle(whole, sparse)
	}
	held := map[int64]string{101: "unresolved failed", 102: "unresolved passed", 205: "current passed"}
	wants := func(what string, pr record.PullRequest, want map[int64]string) {
		t.Helper()
		if pr.CurrentReport() == nil || !reflect.DeepEqual(runStandings(pr.Report), want) || pr.Report.Incomplete() != (len(want) > 1) {
			t.Fatalf("%s the report holds %v, incomplete %t, want %v", what, runStandings(pr.Report), pr.Report.Incomplete(), want)
		}
	}

	pr := start()
	wants("beside a settlement that lists run 205 alone", pr, held)
	for range 2 {
		if pr = settle(pr, unknown); pr.CurrentReport() != nil || len(pr.Report.Details) != 0 {
			t.Fatalf("a settlement with no readable runs shows %+v, want an unknown result alone", pr.Report)
		}
	}
	stale := reportedCandidate("head", 2, "success")
	if after, applied := ApplyCheckSettlement(restartedReport(t, pr), stale); applied || !reflect.DeepEqual(after.Report, pr.Report) {
		t.Fatalf("a settlement older than the unknown one was applied: %+v", after.Report)
	}
	unknownPR := pr
	pr = settle(pr, sparse)
	wants("after two unknown reports and a restart", pr, held)
	failing := settle(unknownPR, func(in *SettlementCandidate) {
		in.CheckRuns, in.Failing = append(in.CheckRuns, record.AttemptRun{Name: "build", ID: 300}), []string{"build"}
		in.Report.Details = append(in.Report.Details, record.CheckRunDetail{Name: "build", ID: 300, Status: "completed", Conclusion: "failure", Group: "failed", Disposition: "current", AppID: 57789})
	})
	if standing := runStandings(failing.Report); standing[300] != "current failed" || standing[101] != "unresolved failed" {
		t.Fatalf("a new failure beside the held runs leaves %v, want run 300 current and run 101 unresolved", standing)
	}

	retired := settle(pr, func(in *SettlementCandidate) { in.Report.Superseded = []int64{101, 102} })
	wants("once the listener names both held runs as superseded", retired, map[int64]string{205: "current passed"})
	retired = settle(retired, func(in *SettlementCandidate) {
		unknown(in)
		in.CheckRuns = []record.AttemptRun{{Name: "test", ID: 205}, {Name: "deploy", ID: 102}}
	})
	wants("after an unknown report that mentions a replaced run", settle(retired, sparse), map[int64]string{205: "current passed"})

	learned := settle(settle(unknownPR, func(in *SettlementCandidate) {
		unknown(in)
		in.CheckRuns, in.Failing, in.Cancelled = append(in.CheckRuns, record.AttemptRun{Name: "build", ID: 301}), []string{"build", "audit"}, nil
	}), func(in *SettlementCandidate) {
		unknown(in)
		in.CheckRuns = append(in.CheckRuns, record.AttemptRun{Name: "build", ID: 302})
	})
	learned = settle(learned, sparse)
	if standing := runStandings(learned.Report); standing[301] != "unresolved failed" || standing[302] != "unresolved passed" ||
		!reflect.DeepEqual(learned.Report.NamedOnly, []record.NamedOutcome{{Name: "audit", Conclusion: record.RunFailed}}) {
		t.Fatalf("what the unknown settlements first told leaves %v and %v, want runs 301 and 302 unresolved and audit by name", standing, learned.Report.NamedOnly)
	}

	moved := unknownPR
	moved.Generation, moved.Snapshot = generation+1, "written-without-a-report"
	generation++
	if standing := runStandings(settle(moved, sparse).Report); standing[101] != "" {
		t.Fatalf("a report of an earlier version came back as %v, want none of its runs", standing)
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

func TestARunKeepsItsLatestKnownOutcome(t *testing.T) {
	t.Parallel()
	type outcome struct {
		word  string
		group record.CheckRunGroup
	}
	passed, failed := outcome{"success", record.GroupPassed}, outcome{"failure", record.GroupFailed}
	failedNoWord, cancelledNoWord := outcome{"", record.GroupFailed}, outcome{"", record.GroupCancelled}
	neutral := outcome{"neutral", record.GroupSkipped}
	for _, tc := range []struct {
		name                      string
		listed, first, then, want outcome
	}{
		{"a later failure by name", passed, passed, failed, failed},
		{"a later success by name", failed, failed, passed, passed},
		{"an unchanged success by name after a listed failure", failed, passed, passed, failed},
		{"no result by name after a listed failure", failed, passed, outcome{"", record.GroupPassed}, failed},
		{"an explicit failure without a raw conclusion", passed, passed, failedNoWord, failedNoWord},
		{"an explicit cancellation without a raw conclusion", passed, passed, cancelledNoWord, cancelledNoWord},
		{"a repeated failure without a raw conclusion", passed, failedNoWord, failedNoWord, passed},
		{"a repeated conclusion in another group", neutral, neutral, outcome{"neutral", record.GroupPassed}, neutral},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			byName := func(in *SettlementCandidate, id int64, as outcome) {
				run := record.AttemptRun{Name: "test", ID: id, GitHubConclusion: as.word}
				switch as.group {
				case record.GroupFailed:
					in.Failing = []string{"test"}
				case record.GroupCancelled:
					in.Cancelled = []string{"test"}
				case record.GroupSkipped:
					run.Conclusion = record.RunSkipped
				}
				in.CheckRuns = []record.AttemptRun{run}
			}
			first := reportedCandidate("head", 1, tc.listed.word)
			first.Report.Details = first.Report.Details[:1]
			first.Report.Details[0].Group = tc.listed.group
			byName(&first, 101, tc.first)
			pr, _ := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, first)
			unknown := reportedCandidate("head", 2, "success")
			unknown.Report.Details, unknown.Report.Unknown = nil, true
			byName(&unknown, 101, tc.then)
			pr, _ = ApplyCheckSettlement(restartedReport(t, pr), unknown)
			later := reportedCandidate("head", 3, "success")
			later.Report.Details = later.Report.Details[1:]
			byName(&later, 102, passed)
			pr, _ = ApplyCheckSettlement(restartedReport(t, pr), later)
			i := slices.IndexFunc(pr.Report.Details, func(run record.CheckRunDetail) bool { return run.ID == 101 })
			if i < 0 || pr.Report.Details[i].Disposition != record.DispositionUnresolved || (outcome{pr.Report.Details[i].Conclusion, pr.Report.Details[i].Group}) != tc.want {
				t.Fatalf("run 101 left out of a later settlement is reported in %+v, want it unresolved as %+v", pr.Report.Details, tc.want)
			}
		})
	}
}

func TestAReplacedRunThatIsListedAgainIsHeldAgain(t *testing.T) {
	t.Parallel()
	replaced := reportedCandidate("head", 1, "failure")
	replaced.Report.Details, replaced.Report.Superseded = replaced.Report.Details[1:], []int64{101}
	pr, _ := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head"}, replaced)
	if pr.Report.Incomplete() {
		t.Fatalf("a run named as replaced left the report incomplete: %+v", pr.Report)
	}
	pr, _ = ApplyCheckSettlement(restartedReport(t, pr), reportedCandidate("head", 2, "failure"))
	if runStandings(pr.Report)[101] != "current failed" {
		t.Fatalf("run 101 is listed again and stands as %v", runStandings(pr.Report))
	}
	silent := reportedCandidate("head", 3, "success")
	silent.Report.Details = silent.Report.Details[1:]
	if pr, _ = ApplyCheckSettlement(restartedReport(t, pr), silent); runStandings(pr.Report)[101] != "unresolved failed" {
		t.Fatalf("a settlement that leaves out a run listed since it was replaced holds %v, want its failure unresolved", runStandings(pr.Report))
	}
}
