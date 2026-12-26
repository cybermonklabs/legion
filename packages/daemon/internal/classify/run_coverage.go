package classify

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// acceptedReport is the report that a newer settlement of pr's checked head leaves: the runs the settlement lists, as it
// lists them, and each run pr holds that it neither lists nor names as superseded, unresolved. The listener alone decides
// what replaced a run. Its record of a head expires, and one that began again lists only what ran since, so a run it
// leaves out is not thereby replaced. A settlement with no readable runs leaves the report unknown and keeps no earlier
// run.
func acceptedReport(pr record.PullRequest, in SettlementCandidate) *record.CheckRunReport {
	if in.Report == nil && pr.Report == nil {
		return nil
	}
	report := in.Report.Clone()
	if report == nil {
		report = &record.CheckRunReport{}
	}
	report.Head, report.Generation, report.Snapshot = in.Head, in.Generation, in.Snapshot
	if report.Unknown || len(report.Details) == 0 {
		report.Unknown, report.Details, report.Superseded, report.NamedOnly = true, nil, nil, nil
		return report
	}
	accounted := make(map[int64]bool, len(report.Details)+len(report.Superseded))
	for _, run := range report.Details {
		accounted[run.ID] = true
	}
	for _, id := range report.Superseded {
		accounted[id] = true
	}
	for _, run := range heldRuns(pr) {
		if !accounted[run.ID] {
			run.Disposition = record.DispositionUnresolved
			report.Details = append(report.Details, run)
		}
	}
	slices.SortFunc(report.Details, func(a, b record.CheckRunDetail) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	report.NamedOnly = namedOnly(pr, in)
	return report
}

// heldRuns are the runs pr holds for its checked head: those of its run-level report, or, where that is unknown, the
// newest run of each name and the one whose result stands below it, whose source and place in the current runs are not
// known.
func heldRuns(pr record.PullRequest) []record.CheckRunDetail {
	if report := pr.CurrentReport(); report != nil {
		return report.Details
	}
	groups := map[record.RunConclusion]record.CheckRunGroup{record.RunSucceeded: record.GroupPassed, record.RunSkipped: record.GroupSkipped,
		record.RunFailed: record.GroupFailed, record.RunCancelled: record.GroupCancelled}
	runs := make([]record.CheckRunDetail, 0, len(pr.CheckRuns))
	add := func(name string, app int64, run record.RunVerdict) {
		runs = append(runs, record.CheckRunDetail{Name: name, ID: run.ID, Conclusion: run.GitHubConclusion, Group: groups[run.Conclusion],
			Disposition: record.DispositionUnresolved, AppID: app})
	}
	for _, run := range pr.CheckRuns {
		add(run.Name, run.AppID, record.RunVerdict{ID: run.ID, Conclusion: run.Conclusion, GitHubConclusion: run.GitHubConclusion})
		if run.Verdict.ID != 0 {
			add(run.Name, 0, run.Verdict)
		}
	}
	return runs
}

// namedOnly are the failures and cancellations that pr or the settlement knows with no run id. They stay while the head's
// report is readable: a run of the same name does not show that it is the one that failed.
func namedOnly(pr record.PullRequest, in SettlementCandidate) []record.NamedOutcome {
	var outcomes []record.NamedOutcome
	if report := pr.CurrentReport(); report != nil {
		outcomes = slices.Clone(report.NamedOnly)
	}
	add := func(runs []record.AttemptRun, names []string, conclusion record.RunConclusion) {
		for _, name := range names {
			if !slices.ContainsFunc(runs, func(run record.AttemptRun) bool { return run.Name == name }) {
				outcomes = append(outcomes, record.NamedOutcome{Name: name, Conclusion: conclusion})
			}
		}
	}
	add(pr.CheckRuns, pr.Failing, record.RunFailed)
	add(pr.CheckRuns, pr.Cancelled, record.RunCancelled)
	add(in.CheckRuns, in.Failing, record.RunFailed)
	add(in.CheckRuns, in.Cancelled, record.RunCancelled)
	slices.SortFunc(outcomes, record.NamedOutcome.Compare)
	return slices.Compact(outcomes)
}
