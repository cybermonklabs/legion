package classify

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func acceptedReport(pr record.PullRequest, in SettlementCandidate) *record.CheckRunReport {
	if in.Report == nil && pr.Report == nil {
		return nil
	}
	report := in.Report.Clone()
	if report == nil {
		report = &record.CheckRunReport{}
	}
	report.Head, report.Generation, report.Snapshot = in.Head, in.Generation, in.Snapshot
	report.Unknown = report.Unknown || len(report.Details) == 0
	named, byApp := nameLevelRuns(stampedRuns(in)), report.Hidden
	byApp = slices.DeleteFunc(byApp, func(run record.CheckRunDetail) bool {
		return slices.ContainsFunc(named, func(of record.CheckRunDetail) bool { return of.ID == run.ID })
	})
	report.Hidden = nil
	if report.Unknown {
		report.Details, report.Superseded = nil, nil
	}
	accounted := make(map[int64]bool, len(report.Details)+len(report.Superseded))
	for _, run := range report.Details {
		accounted[run.ID] = true
	}
	if prior := pr.AcceptedReport(); prior != nil {
		for _, id := range prior.Superseded {
			if !accounted[id] {
				report.Superseded = append(report.Superseded, id)
			}
		}
		slices.Sort(report.Superseded)
		report.Superseded = slices.Compact(report.Superseded)
	}
	for _, id := range report.Superseded {
		accounted[id] = true
	}
	var held []record.CheckRunDetail
	at := map[int64]int{}
	hold := func(runs []record.CheckRunDetail, news func(record.CheckRunDetail) bool) {
		for _, run := range runs {
			i, repeated := at[run.ID]
			switch {
			case accounted[run.ID]:
			case !repeated:
				at[run.ID] = len(held)
				run.Disposition = record.DispositionUnresolved
				held = append(held, run)
			case news(run):
				held[i].Status, held[i].Conclusion, held[i].Group = "completed", run.Conclusion, run.Group
			}
		}
	}
	told := map[int64]record.CheckRunDetail{}
	for _, run := range nameLevelRuns(pr.CheckRuns) {
		told[run.ID] = run
	}
	hold(heldRuns(pr), func(record.CheckRunDetail) bool { return false })
	hold(named, func(run record.CheckRunDetail) bool {
		prior := told[run.ID]
		return run.Conclusion != "" && run.Conclusion != prior.Conclusion || redRun(run) && run.Group != prior.Group
	})
	hold(byApp, redRun)
	if report.Unknown {
		report.Hidden = byNameAndID(held)
	} else {
		report.Details = byNameAndID(append(report.Details, held...))
	}
	report.NamedOnly = namedOnly(pr, in)
	return report
}

func redRun(run record.CheckRunDetail) bool {
	return run.Group == record.GroupFailed || run.Group == record.GroupCancelled
}

func byNameAndID(runs []record.CheckRunDetail) []record.CheckRunDetail {
	slices.SortFunc(runs, func(a, b record.CheckRunDetail) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return runs
}

func heldRuns(pr record.PullRequest) []record.CheckRunDetail {
	report := pr.AcceptedReport()
	switch {
	case report == nil:
		return nameLevelRuns(pr.CheckRuns)
	case report.Unknown:
		return slices.Concat(report.Hidden, nameLevelRuns(pr.CheckRuns))
	}
	return report.Details
}

func nameLevelRuns(checks []record.AttemptRun) []record.CheckRunDetail {
	groups := map[record.RunConclusion]record.CheckRunGroup{record.RunSucceeded: record.GroupPassed, record.RunSkipped: record.GroupSkipped,
		record.RunFailed: record.GroupFailed, record.RunCancelled: record.GroupCancelled}
	runs := make([]record.CheckRunDetail, 0, len(checks))
	add := func(name string, app int64, run record.RunVerdict) {
		runs = append(runs, record.CheckRunDetail{Name: name, ID: run.ID, Conclusion: run.GitHubConclusion, Group: groups[run.Conclusion],
			Disposition: record.DispositionUnresolved, AppID: app})
	}
	for _, run := range checks {
		add(run.Name, run.AppID, record.RunVerdict{ID: run.ID, Conclusion: run.Conclusion, GitHubConclusion: run.GitHubConclusion})
		if run.Verdict.ID != 0 {
			add(run.Name, 0, run.Verdict)
		}
	}
	return runs
}

func namedOnly(pr record.PullRequest, in SettlementCandidate) []record.NamedOutcome {
	var outcomes []record.NamedOutcome
	if report := pr.AcceptedReport(); report != nil {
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
