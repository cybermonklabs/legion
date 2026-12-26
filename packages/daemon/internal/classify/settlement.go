package classify

import (
	"sort"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

type SettlementClassification string

const (
	SettlementStale        SettlementClassification = "stale"
	SettlementDuplicate    SettlementClassification = "duplicate"
	SettlementConflict     SettlementClassification = "conflict"
	SettlementNewer        SettlementClassification = "newer"
	SettlementStatusesOnly SettlementClassification = "statuses-only"
)

type SettlementCandidate struct {
	Head       string                 `json:"head"`
	CheckRuns  []record.AttemptRun    `json:"checkRuns"`
	Generation int64                  `json:"generation"`
	Snapshot   string                 `json:"snapshot"`
	Report     *record.CheckRunReport `json:"report,omitempty"`
	Failing    []string               `json:"failing"`
	Cancelled  []string               `json:"cancelled"`
	Concluded  []record.AttemptRun    `json:"concluded,omitempty"`
	Statuses   []record.CommitStatus  `json:"statuses,omitempty"`
}

type CiOutcome struct {
	Failing   []string `json:"failing"`
	Cancelled []string `json:"cancelled"`
}

func ClassifySettlement(pr record.PullRequest, in SettlementCandidate) SettlementClassification {
	if pr.CheckRuns == nil {
		return SettlementNewer
	}

	order := CompareAttemptSets(pr.CheckRuns, in.CheckRuns)
	if order == AttemptSetNewer || order == AttemptSetMixed || (order == AttemptSetEqual && in.Generation > pr.Generation) {
		return SettlementNewer
	}
	if statusNews(pr, in) {
		return SettlementStatusesOnly
	}
	if order == AttemptSetOlder || in.Generation < pr.Generation {
		return SettlementStale
	}
	if in.Snapshot == pr.Snapshot {
		return SettlementDuplicate
	}
	return SettlementConflict
}

func statusNews(pr record.PullRequest, in SettlementCandidate) bool {
	kept := make(map[string]time.Time, len(pr.Statuses))
	for _, status := range pr.Statuses {
		if status.StampedWith(in.Head) {
			kept[status.Context] = status.CreatedAt
		}
	}
	for _, status := range in.Statuses {
		createdAt, held := kept[status.Context]
		if !held || status.CreatedAt.After(createdAt) {
			return true
		}
	}
	return false
}

func EffectiveOutcome(pr record.PullRequest, in SettlementCandidate) CiOutcome {
	reported := make(map[string]struct{}, len(in.CheckRuns)+len(in.Failing)+len(in.Cancelled))
	for _, run := range in.CheckRuns {
		if !run.RanNothing() {
			reported[run.Name] = struct{}{}
		}
	}
	for _, names := range [][]string{in.Failing, in.Cancelled} {
		for _, name := range names {
			reported[name] = struct{}{}
		}
	}
	kept := func(incoming, stored []string) []string {
		names := append(make([]string, 0, len(incoming)+len(stored)), incoming...)
		for _, name := range stored {
			if _, found := reported[name]; !found {
				names = append(names, name)
			}
		}
		return names
	}
	return CiOutcome{Failing: kept(in.Failing, pr.Failing), Cancelled: kept(in.Cancelled, pr.Cancelled)}
}

func stampedRuns(in SettlementCandidate) []record.AttemptRun {
	concluded := make(map[string]record.RunConclusion, len(in.Failing)+len(in.Cancelled))
	for _, name := range in.Cancelled {
		concluded[name] = record.RunCancelled
	}
	for _, name := range in.Failing {
		concluded[name] = record.RunFailed
	}
	older := make(map[string]record.AttemptRun, len(in.Concluded))
	for _, run := range in.Concluded {
		older[run.Name] = run
	}
	runs := make([]record.AttemptRun, 0, len(in.CheckRuns))
	for _, run := range in.CheckRuns {
		run.Head = in.Head
		if conclusion, listed := concluded[run.Name]; listed {
			run.Conclusion = conclusion
		} else if run.Conclusion != record.RunSkipped {
			run.Conclusion = record.RunSucceeded
		}
		run.Verdict = record.RunVerdict{}
		if below, kept := older[run.Name]; kept && run.RanNothing() && below.ID < run.ID && below.Conclusion != "" {
			run.Verdict = record.RunVerdict{ID: below.ID, Conclusion: below.Conclusion, GitHubConclusion: below.GitHubConclusion}
		}
		runs = append(runs, run)
	}
	return runs
}

func mergedStatuses(pr record.PullRequest, in SettlementCandidate, classified SettlementClassification) []record.CommitStatus {
	byContext := make(map[string]record.CommitStatus, len(pr.Statuses)+len(in.Statuses))
	for _, status := range pr.Statuses {
		if status.StampedWith(in.Head) {
			byContext[status.Context] = status
		}
	}
	for _, status := range in.Statuses {
		if kept, held := byContext[status.Context]; held && (kept.CreatedAt.After(status.CreatedAt) ||
			(classified == SettlementStatusesOnly && kept.CreatedAt.Equal(status.CreatedAt))) {
			continue
		}
		status.Head = in.Head
		byContext[status.Context] = status
	}
	statuses := make([]record.CommitStatus, 0, len(byContext))
	for _, status := range byContext {
		statuses = append(statuses, status)
	}
	sort.Slice(statuses, func(i, j int) bool { return statuses[i].Context < statuses[j].Context })
	return statuses
}

func concludedBy(fence []record.AttemptRun, outcome CiOutcome) CiOutcome {
	decided := make(map[string]record.RunConclusion, len(fence))
	for _, run := range fence {
		switch {
		case run.RanNothing():
			if run.Verdict.ID != 0 {
				decided[run.Name] = run.Verdict.Conclusion
			}
		case run.Conclusion != "":
			decided[run.Name] = run.Conclusion
		}
	}
	names := func(listed []string, conclusion record.RunConclusion) []string {
		var kept []string
		seen := make(map[string]bool, len(listed))
		for _, name := range listed {
			if got, found := decided[name]; found && got != conclusion {
				continue
			}
			if !seen[name] {
				seen[name], kept = true, append(kept, name)
			}
		}
		for _, run := range fence {
			if got, found := decided[run.Name]; found && got == conclusion && !seen[run.Name] {
				seen[run.Name], kept = true, append(kept, run.Name)
			}
		}
		return kept
	}
	return CiOutcome{Failing: names(outcome.Failing, record.RunFailed), Cancelled: names(outcome.Cancelled, record.RunCancelled)}
}

func acceptedReport(in SettlementCandidate, previous *record.CheckRunReport) *record.CheckRunReport {
	if in.Report == nil && previous == nil {
		return nil
	}
	report := in.Report.Clone()
	if report == nil {
		report = &record.CheckRunReport{Unknown: true}
	}
	report.Head, report.Generation, report.Snapshot = in.Head, in.Generation, in.Snapshot
	if report.Unknown || len(report.Details) == 0 {
		report.Unknown, report.Details = true, nil
	}
	return report
}
