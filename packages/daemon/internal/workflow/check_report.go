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

var reportOutcomeOrder = []string{"failed", "cancelled", "unresolved", "running", "queued", "skipped", "passed"}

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
		return cmp.Or(cmp.Compare(reportPriority(a), reportPriority(b)), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return runs
}

func reportEntry(run record.CheckRunDetail) string {
	word := run.Conclusion
	if word == "" {
		word = run.Status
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
	name, suite, path, event, status, conclusion string
	app                                          int64
	group                                        record.CheckRunGroup
	disposition                                  record.CheckRunDisposition
}

func sameReportRuns(a, b *record.CheckRunReport, omitSkipped bool) bool {
	previous := make(map[int64]runNews, len(b.Details))
	for _, run := range b.Details {
		previous[run.ID] = newsOfRun(run)
	}
	for _, run := range a.Details {
		if before, shared := previous[run.ID]; shared && before != newsOfRun(run) {
			return false
		}
	}
	return maps.Equal(reportNews(a, omitSkipped), reportNews(b, omitSkipped))
}

func newsOfRun(run record.CheckRunDetail) runNews {
	return runNews{name: run.Name, suite: run.CheckSuiteID, path: run.WorkflowPath, event: run.WorkflowEvent,
		status: run.Status, conclusion: run.Conclusion, app: run.AppID, group: run.Group, disposition: run.Disposition}
}

func reportNews(report *record.CheckRunReport, omitSkipped bool) map[runNews]int {
	news := make(map[runNews]int, len(report.Details))
	for _, run := range report.Details {
		if omitSkipped && run.Disposition == record.DispositionCurrent && run.Conclusion == "skipped" {
			continue
		}
		news[newsOfRun(run)]++
	}
	return news
}

func detailedCIListed(pr record.PullRequest, report *record.CheckRunReport, statusesUnread bool, told map[int64]bool) (string, string) {
	runs := sortedReport(report)
	lead, notListed, countsLead := ". Check runs: ", "; not listed: ", "; run counts: "
	counts := reportCountText(countReport(runs), false)
	statuses := keptStatuses(pr, pr.CheckedHead)
	var keptStatusesText, listed []string
	omitted := reportCounts{}
	budget := wakeChecksBytes - max(len(lead), len(listedNoChecks)) - len(notListed) - len(countsLead) - 2*len(counts)
	budget -= len(listedStatusesEnd) + len(reportSkippedClause(report))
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
	appendRun := func(run record.CheckRunDetail) {
		if deliveredFailureRun(run, told) {
			omitted[reportOutcomeOf(run)]++
			return
		}
		entry := reportEntry(run)
		if fits(entry) {
			listed = append(listed, entry)
		} else {
			omitted[reportOutcomeOf(run)]++
		}
	}
	priorityEnd := 0
	for priorityEnd < len(runs) && reportPriority(runs[priorityEnd]) <= 2 {
		appendRun(runs[priorityEnd])
		priorityEnd++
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
	checks += countsLead + counts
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

func describeReport(report *record.CheckRunReport, head string, statuses []record.CommitStatus, name func(string) string) string {
	counts := countReport(report.Details)
	statusClause := failedStatusClause(statuses, name)
	var result string
	switch {
	case counts["failed"] > 0:
		result = fmt.Sprintf("%s has %d failed check runs", head, counts["failed"])
	case counts["cancelled"] > 0:
		result = fmt.Sprintf("%s has %d cancelled check runs", head, counts["cancelled"])
	case counts["unresolved"] > 0:
		result = head + " has unresolved current check-run membership"
	case counts["queued"] > 0 || counts["running"] > 0:
		result = head + " has unfinished check runs"
	case counts["skipped"] > 0:
		result = head + " had no failed or cancelled check"
	case counts["passed"] > 0 && statusClause != "":
		result = head + " passed every check run"
	case counts["passed"] > 0:
		result = head + " passed every check"
	default:
		result = head + " has no current check run that ran"
	}
	return result + reportSkippedClause(report) + statusClause
}

func failedStatusClause(statuses []record.CommitStatus, name func(string) string) string {
	var failed []string
	for _, status := range statuses {
		if status.Failed() {
			failed = append(failed, status.Context)
		}
	}
	slices.Sort(failed)
	if len(failed) == 0 {
		return ""
	}
	budget := wakeChecksBytes / 2
	var named []string
	for _, status := range failed {
		text := name(status)
		if len(text)+2 > budget {
			break
		}
		budget -= len(text) + 2
		named = append(named, text)
	}
	what := "status "
	if len(failed) > 1 {
		what = "statuses "
	}
	text := "; failed commit " + what + strings.Join(named, ", ")
	if left := len(failed) - len(named); left > 0 {
		text += fmt.Sprintf(summaryLeftOut, left)
	}
	return text
}
