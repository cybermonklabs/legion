package intake

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func rawCheckReport(value, superseded, byApp json.RawMessage, head string, generation int64, snapshot string) (*record.CheckRunReport, []string) {
	report := &record.CheckRunReport{Head: head, Generation: generation, Snapshot: snapshot, Unknown: true}
	hidden, unread := rawAppRuns(byApp)
	report.Hidden = hidden
	if value == nil || string(value) == "null" {
		return report, unread
	}
	unknown := func(defect string) (*record.CheckRunReport, []string) {
		return report, append(unread, "check_run_details "+defect+": the run-level result of "+head+" is unknown")
	}
	var incoming []json.RawMessage
	if err := json.Unmarshal(value, &incoming); err != nil {
		return unknown("is not a list of runs")
	}
	if len(incoming) == 0 {
		return report, unread
	}
	details := make([]record.CheckRunDetail, 0, len(incoming))
	seen := make(map[int64]bool, len(incoming))
	for _, entry := range incoming {
		run, defect := rawCheckDetail(entry)
		if defect == "" && seen[run.ID] {
			defect = fmt.Sprintf("names run %d twice", run.ID)
		}
		if defect != "" {
			return unknown(defect)
		}
		seen[run.ID] = true
		details = append(details, run)
	}
	slices.SortFunc(details, func(a, b record.CheckRunDetail) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	report.Unknown, report.Details, report.Hidden = false, details, nil
	ids, defect := rawSuperseded(superseded, seen)
	if defect != "" {
		return report, []string{"superseded_run_ids " + defect + ": no run of " + head + " is taken as replaced"}
	}
	report.Superseded = ids
	return report, nil
}

func rawAppRuns(value json.RawMessage) (runs []record.CheckRunDetail, unread []string) {
	if value == nil || string(value) == "null" {
		return nil, nil
	}
	var incoming []json.RawMessage
	if err := json.Unmarshal(value, &incoming); err != nil {
		return nil, []string{"check_runs_by_app is not a list of runs: no run is read from it"}
	}
	for _, entry := range incoming {
		var run record.CheckRunDetail
		if err := json.Unmarshal(entry, &run); err != nil || run.Name == "" || run.ID <= 0 || run.AppID < 0 || run.Conclusion != "" && !conclusionWord.MatchString(run.Conclusion) {
			unread = append(unread, "check_runs_by_app has an entry without a name, a positive run id or a readable conclusion: that run is not read")
			continue
		}
		if run.Conclusion == "" {
			continue
		}
		group, _ := detailGroup("completed", run.Conclusion)
		runs = append(runs, record.CheckRunDetail{Name: run.Name, ID: run.ID, Status: "completed", Conclusion: run.Conclusion, Group: group,
			Disposition: record.DispositionUnresolved, AppID: run.AppID})
	}
	return runs, unread
}

func rawSuperseded(value json.RawMessage, listed map[int64]bool) ([]int64, string) {
	if value == nil || string(value) == "null" {
		return nil, ""
	}
	var ids []int64
	if err := json.Unmarshal(value, &ids); err != nil {
		return nil, "is not a list of run ids"
	}
	for _, id := range ids {
		if id <= 0 {
			return nil, "holds an id that is not positive"
		}
		if listed[id] {
			return nil, fmt.Sprintf("names run %d, which the settlement lists", id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), ""
}

func rawCheckDetail(value json.RawMessage) (record.CheckRunDetail, string) {
	var incoming struct {
		record.CheckRunDetail
		Conclusion json.RawMessage `json:"conclusion"`
		AppID      *int64          `json:"app_id"`
		RunAttempt *int64          `json:"run_attempt"`
	}
	if err := json.Unmarshal(value, &incoming); err != nil {
		return record.CheckRunDetail{}, "has an entry with unreadable fields"
	}
	run := incoming.CheckRunDetail
	if run.Name == "" || run.ID <= 0 {
		return run, "has an entry without a name and a positive run id"
	}
	if run.Disposition != record.DispositionCurrent && run.Disposition != record.DispositionUnresolved {
		return run, fmt.Sprintf("gives run %d no current or unresolved disposition", run.ID)
	}
	var word string
	if incoming.Conclusion != nil {
		if string(incoming.Conclusion) == "null" || json.Unmarshal(incoming.Conclusion, &word) != nil || word != "" && !conclusionWord.MatchString(word) {
			return run, fmt.Sprintf("gives run %d no readable conclusion", run.ID)
		}
	}
	run.Conclusion = word
	group, known := detailGroup(run.Status, run.Conclusion)
	if !known || group != run.Group {
		return run, fmt.Sprintf("gives run %d a status, conclusion and group that do not agree", run.ID)
	}
	for _, id := range []struct{ name, value string }{{"check_suite_id", run.CheckSuiteID}, {"workflow_run_id", run.WorkflowRunID}} {
		if id.value == "" {
			continue
		}
		if parsed, err := strconv.ParseUint(id.value, 10, 64); err != nil || parsed == 0 {
			return run, fmt.Sprintf("gives run %d an invalid %s", run.ID, id.name)
		}
	}
	for _, number := range []struct {
		name  string
		value *int64
		into  *int64
	}{{"app_id", incoming.AppID, &run.AppID}, {"run_attempt", incoming.RunAttempt, &run.RunAttempt}} {
		if number.value == nil {
			continue
		}
		if *number.value <= 0 {
			return run, fmt.Sprintf("gives run %d an invalid %s", run.ID, number.name)
		}
		*number.into = *number.value
	}
	return run, ""
}

func detailGroup(status, conclusion string) (record.CheckRunGroup, bool) {
	switch status {
	case "in_progress":
		return record.GroupRunning, conclusion == ""
	case "queued", "requested", "waiting", "pending":
		return record.GroupQueued, conclusion == ""
	case "completed":
		switch cievidence.Conclusion(conclusion).Class() {
		case cievidence.ClassPass:
			return record.GroupPassed, true
		case cievidence.ClassNoResult:
			return record.GroupSkipped, true
		case cievidence.ClassCancelled:
			return record.GroupCancelled, true
		case cievidence.ClassNotCompleted:
			return record.GroupRunning, true
		default:
			return record.GroupFailed, true
		}
	}
	return "", false
}

func rawRunCounts(value json.RawMessage) string {
	if value == nil || string(value) == "null" {
		return ""
	}
	var counts map[string]json.RawMessage
	if err := json.Unmarshal(value, &counts); err != nil || counts == nil {
		return "is not an object of nonnegative whole numbers"
	}
	for _, group := range []string{"passed", "failed", "cancelled", "skipped", "queued", "running", "unresolved"} {
		count, ok := rawInt64(counts, group)
		if !ok || count < 0 {
			return "has no readable nonnegative " + group + " count"
		}
	}
	return ""
}
