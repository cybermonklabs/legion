package workflow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const runResultUnknown = "run-level check result unknown; legacy check names are not a complete run list"

const (
	reportUnknown    = ". The run-level check result is unknown: the check names below are not a complete run list"
	reportIncomplete = ". The run-level check result is incomplete"
	reportNamedOnly  = ". Known by name alone, with no run id: "
	reportNamedMore  = " and %d more"
)

var reportOutcomeOrder = []string{"failed", "cancelled", "unresolved", "running", "queued", "skipped", "passed"}

func withoutReplacedRuns(pr record.PullRequest) record.PullRequest {
	report := pr.AcceptedReport()
	if report == nil || len(report.Superseded) == 0 || pr.CurrentReport() != nil {
		return pr
	}
	replaced := func(id int64) bool { return slices.Contains(report.Superseded, id) }
	outcomes := map[string]record.RunConclusion{}
	runs := make([]record.AttemptRun, 0, len(pr.CheckRuns))
	for _, run := range pr.CheckRuns {
		if !replaced(run.ID) && (!run.RanNothing() || !replaced(run.Verdict.ID)) {
			runs = append(runs, run)
			continue
		}
		outcomes[run.Name] = ""
		if standing, known := standingRun(report, run, replaced); known {
			outcomes[run.Name] = standing.Conclusion
			runs = append(runs, standing)
		}
	}
	names := func(settled []string, conclusion record.RunConclusion) []string {
		kept := slices.DeleteFunc(slices.Clone(settled), func(name string) bool {
			_, changed := outcomes[name]
			return changed
		})
		for _, name := range slices.Sorted(maps.Keys(outcomes)) {
			if outcomes[name] == conclusion {
				kept = append(kept, name)
			}
		}
		return kept
	}
	pr.CheckRuns, pr.Failing, pr.Cancelled = runs, names(pr.Failing, record.RunFailed), names(pr.Cancelled, record.RunCancelled)
	return pr
}

func standingRun(report *record.CheckRunReport, run record.AttemptRun, replaced func(int64) bool) (record.AttemptRun, bool) {
	standing := record.AttemptRun{Name: run.Name, Head: run.Head}
	for _, held := range report.Hidden {
		if held.Name != run.Name || held.Group != record.GroupFailed && (held.Group != record.GroupCancelled || standing.Conclusion == record.RunFailed) {
			continue
		}
		standing.ID, standing.AppID, standing.GitHubConclusion, standing.Conclusion = held.ID, held.AppID, held.Conclusion, record.RunFailed
		if held.Group == record.GroupCancelled {
			standing.Conclusion = record.RunCancelled
		}
	}
	if standing.ID != 0 {
		return standing, true
	}
	if below := run.Verdict; run.RanNothing() && below.ID != 0 && !replaced(below.ID) {
		standing.ID, standing.Conclusion, standing.GitHubConclusion = below.ID, below.Conclusion, below.GitHubConclusion
		return standing, true
	}
	for _, outcome := range report.NamedOnly {
		if outcome.Name == run.Name {
			standing.Conclusion = outcome.Conclusion
		}
	}
	switch {
	case standing.Conclusion != "":
		return standing, true
	case !replaced(run.ID):
		return run, true
	case run.GitHubConclusion == "" && (run.Conclusion == record.RunFailed || run.Conclusion == record.RunCancelled):
		standing.Conclusion = run.Conclusion
		return standing, true
	}
	return run, false
}

type reportCounts map[string]int

func reportOutcomeOf(run record.CheckRunDetail) string {
	if run.Disposition == record.DispositionUnresolved {
		return "unresolved"
	}
	return string(run.Group)
}

func countReport(runs []record.CheckRunDetail) reportCounts {
	counts := make(reportCounts, len(reportOutcomeOrder))
	for _, run := range runs {
		counts[reportOutcomeOf(run)]++
	}
	return counts
}

func reportCountText(counts reportCounts, nonzero bool) string {
	var words []string
	for _, outcome := range []string{"passed", "failed", "cancelled", "skipped", "queued", "running", "unresolved"} {
		if !nonzero || counts[outcome] > 0 {
			words = append(words, fmt.Sprintf("%d %s", counts[outcome], outcome))
		}
	}
	return strings.Join(words, ", ")
}

func reportPriority(run record.CheckRunDetail) int {
	return slices.Index(reportOutcomeOrder, reportOutcomeOf(run))
}

func sortedReport(r *record.CheckRunReport) []record.CheckRunDetail {
	runs := slices.Clone(r.Details)
	slices.SortFunc(runs, func(a, b record.CheckRunDetail) int {
		return cmp.Or(cmp.Compare(reportPriority(a), reportPriority(b)),
			cmp.Compare(slices.Index(reportOutcomeOrder, string(a.Group)), slices.Index(reportOutcomeOrder, string(b.Group))),
			cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return runs
}

func reportEntry(run record.CheckRunDetail) string {
	word := cmp.Or(run.Conclusion, run.Status, string(run.Group))
	if word == "completed" {
		word = string(run.Group)
	}
	about := []string{"run " + strconv.FormatInt(run.ID, 10)}
	if run.Disposition == record.DispositionUnresolved {
		about = append(about, "observed "+word)
		word = "unresolved"
	}
	switch {
	case run.Workflow != "":
		about = append(about, strconv.Quote(run.Workflow))
	case run.WorkflowPath != "":
		about = append(about, strconv.Quote(run.WorkflowPath))
	}
	if run.WorkflowRunID != "" {
		about = append(about, "workflow run "+run.WorkflowRunID)
	}
	if run.RunAttempt > 0 {
		about = append(about, "attempt "+strconv.FormatInt(run.RunAttempt, 10))
	}
	if run.AppID > 0 {
		about = append(about, listedApp+strconv.FormatInt(run.AppID, 10))
	} else {
		about = append(about, listedNoApp)
	}
	if run.CheckSuiteID != "" {
		about = append(about, "suite "+run.CheckSuiteID)
	}
	return strconv.Quote(run.Name) + " " + word + " (" + strings.Join(about, ", ") + ")"
}

func reportSkippedClause(report *record.CheckRunReport) string {
	if report != nil {
		for _, run := range report.Details {
			if run.Conclusion == "skipped" {
				return "; " + skippedRanNothing
			}
		}
	}
	return ""
}

func sameReportNews(a, b *record.CheckRunReport) bool {
	if a == nil || b == nil {
		return a == b
	}
	return sameReportRuns(a, b, false)
}

func reportChangesOnlySkipped(now, told *record.CheckRunReport) bool {
	if sameReportNews(now, told) {
		return true
	}
	if now == nil || told == nil {
		return false
	}
	return sameReportRuns(now, told, true)
}

type runNews struct {
	name, path, event, workflowRun, status, conclusion string
	app                                                int64
	group                                              record.CheckRunGroup
	disposition                                        record.CheckRunDisposition
}

func sameReportRuns(a, b *record.CheckRunReport, omitSkipped bool) bool {
	previous, workflowRuns := make(map[int64]runNews, len(b.Details)), map[string]bool{}
	for _, run := range b.Details {
		previous[run.ID], workflowRuns[run.WorkflowRunID] = newsOfRun(run), false
	}
	for _, run := range a.Details {
		if before, shared := previous[run.ID]; shared && before != newsOfRun(run) {
			return false
		}
		if _, shared := workflowRuns[run.WorkflowRunID]; shared {
			workflowRuns[run.WorkflowRunID] = true
		}
	}
	return slices.Equal(a.NamedOnly, b.NamedOnly) && maps.Equal(reportNews(a, workflowRuns, omitSkipped), reportNews(b, workflowRuns, omitSkipped))
}

func newsOfRun(run record.CheckRunDetail) runNews {
	return runNews{name: run.Name, path: run.WorkflowPath, event: run.WorkflowEvent,
		status: run.Status, conclusion: run.Conclusion, app: run.AppID, group: run.Group, disposition: run.Disposition}
}

func reportNews(report *record.CheckRunReport, inBoth map[string]bool, omitSkipped bool) map[runNews]int {
	news := make(map[runNews]int, len(report.Details))
	for _, run := range report.Details {
		if omitSkipped && run.Disposition == record.DispositionCurrent && run.Conclusion == "skipped" {
			continue
		}
		of := newsOfRun(run)
		if inBoth[run.WorkflowRunID] {
			of.workflowRun = run.WorkflowRunID
		}
		news[of]++
	}
	return news
}

func detailedCIListed(pr record.PullRequest, report *record.CheckRunReport, statusesUnread bool) (string, string) {
	runs := sortedReport(report)
	lead, notListed, countsLead := ". Check runs: ", "; not listed: ", "; run counts: "
	incomplete := ""
	if report.Incomplete() {
		incomplete = reportIncomplete
	}
	counts := reportCountText(countReport(runs), false)
	statuses := keptStatuses(pr, pr.CheckedHead)
	var keptStatusesText, listed []string
	omitted := reportCounts{}
	budget := wakeChecksBytes - max(len(lead), len(listedNoChecks)) - len(notListed) - len(countsLead) - 2*len(counts)
	budget -= len(incomplete) + len(listedStatusesEnd) + len(reportSkippedClause(report))
	if len(statuses) > 0 {
		budget -= len(listedStatusesLead) + len(fmt.Sprintf(listedLeftOut, len(statuses)))
	}
	if statusesUnread {
		budget -= len(listedStatusesUnread)
	}
	fits := func(text string) bool {
		if len(text)+2 > budget {
			return false
		}
		budget -= len(text) + 2
		return true
	}
	priorityEnd, kept := 0, 0
	for priorityEnd < len(runs) && reportPriority(runs[priorityEnd]) <= 2 {
		kept += len(reportEntry(runs[priorityEnd])) + 2
		priorityEnd++
	}
	if len(report.NamedOnly) > 0 {
		budget -= len(reportNamedOnly) + len(fmt.Sprintf(reportNamedMore, len(report.NamedOnly)))
		first := 0
		if priorityEnd > 0 {
			first = len(reportEntry(runs[0])) + 2
		}
		if first > budget {
			first = 0
		}
		kept = min(kept, max(budget/2, first))
		budget -= kept
		var names []string
		more := ""
		for i, check := range report.NamedOnly {
			entry := strconv.Quote(check.Name) + " " + string(check.Conclusion)
			if !fits(entry) {
				more = fmt.Sprintf(reportNamedMore, len(report.NamedOnly)-i)
				break
			}
			names = append(names, entry)
		}
		incomplete += reportNamedOnly + strings.Join(names, ", ") + more
		budget += kept
	}
	appendRun := func(run record.CheckRunDetail) {
		entry := reportEntry(run)
		if fits(entry) {
			listed = append(listed, entry)
		} else {
			omitted[reportOutcomeOf(run)]++
		}
	}
	for _, run := range runs[:priorityEnd] {
		appendRun(run)
	}
	for _, status := range statuses {
		entry := strconv.Quote(status.Context) + " " + string(status.State)
		if !fits(entry) {
			break
		}
		keptStatusesText = append(keptStatusesText, entry)
	}
	for _, run := range runs[priorityEnd:] {
		appendRun(run)
	}
	checks := lead + strings.Join(listed, ", ")
	if len(listed) == 0 {
		checks = listedNoChecks
	}
	if left := reportCountText(omitted, true); left != "" {
		checks += notListed + left
	}
	checks = incomplete + checks + countsLead + counts
	statusText := ""
	if len(statuses) > 0 {
		statusText = listedStatusesLead + strings.Join(keptStatusesText, ", ")
	}
	if left := len(statuses) - len(keptStatusesText); left > 0 {
		statusText += fmt.Sprintf(listedLeftOut, left)
	}
	if statusesUnread {
		statusText += listedStatusesUnread
	}
	return checks, statusText + listedStatusesEnd
}
