package cistore

import (
	"cmp"
	"encoding/hex"
	"slices"
	"sort"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type category int

const (
	catPassed category = iota
	catFailed
	catRunning
	catQueued
	catCancelled
	catSkipped
)

func classify(c Check) category {
	if c.Status == "completed" {
		switch cievidence.Conclusion(c.Conclusion).Class() {
		case cievidence.ClassPass:
			return catPassed
		case cievidence.ClassNoResult:
			return catSkipped
		case cievidence.ClassCancelled:
			return catCancelled
		case cievidence.ClassNotCompleted:
			return catRunning
		default:
			return catFailed
		}
	}
	switch c.Status {
	case "in_progress":
		return catRunning
	case "queued", "requested", "waiting", "pending":
		return catQueued
	default:
		return catQueued
	}
}

func (c category) name() string {
	switch c {
	case catPassed:
		return "passed"
	case catFailed:
		return "failed"
	case catRunning:
		return "running"
	case catQueued:
		return "queued"
	case catCancelled:
		return "cancelled"
	default:
		return "skipped"
	}
}

type StatusGroup struct {
	Count  int      `json:"count"`
	Checks []string `json:"checks"`
}

type FailingCheck struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type Summary struct {
	Kind                 string            `json:"kind"`
	Repo                 string            `json:"repo"`
	RepositoryID         string            `json:"repository_id,omitempty"`
	RepositoryNodeID     string            `json:"repository_node_id,omitempty"`
	Number               string            `json:"number"`
	SHA                  string            `json:"sha"`
	CheckRuns            []CheckRunRef     `json:"check_runs"`
	CheckRunsByApp       []CheckRunRef     `json:"check_runs_by_app,omitempty"`
	Generation           uint64            `json:"generation"`
	Snapshot             string            `json:"snapshot"`
	SupersededSettlement string            `json:"superseded_settlement,omitempty"`
	Failed               StatusGroup       `json:"failed"`
	Running              StatusGroup       `json:"running"`
	Passed               StatusGroup       `json:"passed"`
	Queued               StatusGroup       `json:"queued"`
	Cancelled            StatusGroup       `json:"cancelled"`
	Skipped              StatusGroup       `json:"skipped"`
	FailingChecks        []FailingCheck    `json:"failing_checks"`
	Statuses             []StatusRef       `json:"statuses,omitempty"`
	ConcludedRuns        []ConcludedRunRef `json:"concluded_runs,omitempty"`
	CheckRunDetails      []CheckRunDetail  `json:"check_run_details,omitempty"`
	RunCounts            *RunCounts        `json:"run_counts,omitempty"`
	SupersededRunIDs     []uint64          `json:"superseded_run_ids,omitempty"`
}

type ConcludedRunRef struct {
	Name       string `json:"name"`
	ID         uint64 `json:"id"`
	Conclusion string `json:"conclusion"`
	Group      string `json:"group"`
}

type CheckRunRef struct {
	Name       string `json:"name"`
	ID         uint64 `json:"id"`
	Conclusion string `json:"conclusion,omitempty"`
	Status     string `json:"status,omitempty"`
	AppID      uint64 `json:"app_id,omitempty"`
}

func openStatus(status string) string {
	if status == "completed" {
		return ""
	}
	return status
}
func checkAppID(check Check) uint64 {
	if !contracts.IsGithubAppID(check.AppID) {
		return 0
	}
	id, err := strconv.ParseUint(check.AppID, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

type StatusRef struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
}

func statusFailed(state string) bool {
	return state == "failure" || state == "error"
}

func SummaryOf(s State) Summary {
	sum, _, _ := summaryOf(s)
	return sum
}

func summaryOf(s State) (sum Summary, reported, eligible []projectedRun) {
	groups := map[category][]string{}
	checkRuns := make([]CheckRunRef, 0)
	var concludedRuns []ConcludedRunRef
	for key, check := range s.Checks {
		name := check.Name
		if name == "" {
			name = key
		}
		if check.CheckRunID > 0 {
			checkRuns = append(checkRuns, CheckRunRef{Name: name, ID: uint64(check.CheckRunID), Conclusion: check.Conclusion, Status: openStatus(check.Status),
				AppID: checkAppID(check)})
		}
		category := classify(check)
		groups[category] = append(groups[category], name)
		if check.Status == "completed" && cievidence.Conclusion(check.Conclusion).RanNothing() && check.Concluded != (ConcludedRun{}) {
			concluded := Check{Status: "completed", Conclusion: check.Concluded.Conclusion}
			concludedRuns = append(concludedRuns, ConcludedRunRef{Name: name, ID: uint64(check.Concluded.CheckRunID), Conclusion: check.Concluded.Conclusion, Group: classify(concluded).name()})
		}
	}
	view := projectRuns(s)
	snapshot := s.snapshotOf(view)
	sort.Slice(checkRuns, func(i, j int) bool { return checkRuns[i].Name < checkRuns[j].Name })
	sort.Slice(concludedRuns, func(i, j int) bool { return concludedRuns[i].Name < concludedRuns[j].Name })
	failed := group(groups[catFailed])
	sum = Summary{
		Kind:             "checks",
		Repo:             s.Owner + "/" + s.Repo,
		RepositoryID:     s.RepositoryID,
		RepositoryNodeID: s.RepositoryNodeID,
		Number:           s.Number,
		SHA:              s.SHA,
		CheckRuns:        checkRuns,
		CheckRunsByApp:   s.summaryAppRuns(checkRuns),
		Generation:       s.Generation,
		Snapshot:         hex.EncodeToString(snapshot[:]),
		Failed:           failed,
		Running:          group(groups[catRunning]),
		Passed:           group(groups[catPassed]),
		Queued:           group(groups[catQueued]),
		Cancelled:        group(groups[catCancelled]),
		Skipped:          group(groups[catSkipped]),
		ConcludedRuns:    concludedRuns,
	}
	seen := observed(s, view)
	eligible = observedRuns(s, view.runs)
	sum.keepHoldingStatus(eligible)
	sum.reportRuns(s, seen)
	if contexts := statusContexts(s.Statuses); contexts != nil {
		sum.Statuses = make([]StatusRef, len(contexts))
		for i, name := range contexts {
			status := s.Statuses[name]
			sum.Statuses[i] = StatusRef{Context: name, State: status.State, CreatedAt: status.CreatedAt}
		}
	}
	if s.EmittedCount > 0 {
		sum.SupersededSettlement = "true"
	}
	return sum, seen.runs, eligible
}

func (s *Summary) keepHoldingStatus(runs []projectedRun) {
	holding := map[uint64]bool{}
	for _, run := range runs {
		if run.holds() {
			holding[uint64(run.CheckRunID)] = true
		}
	}
	for _, refs := range [][]CheckRunRef{s.CheckRuns, s.CheckRunsByApp} {
		for i, ref := range refs {
			if !holding[ref.ID] {
				refs[i].Status = ""
			}
		}
	}
}

func (s *Summary) reportRuns(st State, view runView) {
	runs := view.runs
	s.CheckRunDetails = runDetails(st, runs)
	s.SupersededRunIDs = nil
	for _, id := range view.superseded {
		s.SupersededRunIDs = append(s.SupersededRunIDs, uint64(id))
	}
	s.RunCounts = countsOf(s.CheckRunDetails)
	s.FailingChecks = make([]FailingCheck, 0)
	for _, run := range runs {
		if !run.unresolved && classify(*run.Check) == catFailed {
			s.FailingChecks = append(s.FailingChecks, FailingCheck{Name: run.Name, URL: run.URL})
		}
	}
	slices.SortFunc(s.FailingChecks, func(a, b FailingCheck) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.URL, b.URL))
	})
}

func group(names []string) StatusGroup {
	if names == nil {
		names = []string{}
	}
	sort.Strings(names)
	return StatusGroup{Count: len(names), Checks: names}
}

func (s Summary) FailedChecks() []string {
	names := slices.Concat(s.Failed.Checks, s.Cancelled.Checks)
	for _, status := range s.Statuses {
		if statusFailed(status.State) {
			names = append(names, status.Context)
		}
	}
	slices.Sort(names)
	return slices.Compact(append([]string{}, names...))
}

func (s *Summary) groupUnfinishedNames(runs, eligible []projectedRun) {
	untold := map[string]bool{}
	for _, run := range eligible {
		untold[run.Name] = untold[run.Name] || run.ended
		for _, named := range run.possible {
			untold[named.Name] = untold[named.Name] || run.ended
		}
	}
	names := slices.Concat(s.Running.Checks, s.Queued.Checks)
	s.Running, s.Queued = group(nil), group(nil)
	for _, name := range s.Passed.Checks {
		if untold[name] {
			names = append(names, name)
		}
	}
	s.Passed = group(slices.DeleteFunc(s.Passed.Checks, func(name string) bool { return untold[name] }))
	for i, run := range s.CheckRuns {
		if untold[run.Name] && classify(Check{Status: "completed", Conclusion: run.Conclusion}) == catPassed {
			s.CheckRuns[i].Conclusion = ""
		}
	}
	for _, name := range names {
		of := catSkipped
		for _, run := range runs {
			next := classify(*run.Check)
			if run.Name != name || next == catRunning || next == catQueued || next == catPassed && (run.unresolved || untold[name]) {
				continue
			}
			if of != catFailed && (of != catCancelled || next == catFailed) {
				of = next
			}
		}
		into := s.groupOf(of)
		*into = group(append(slices.Clone(into.Checks), name))
	}
}

func (s *Summary) groupOf(of category) *StatusGroup {
	switch of {
	case catPassed:
		return &s.Passed
	case catFailed:
		return &s.Failed
	case catCancelled:
		return &s.Cancelled
	default:
		return &s.Skipped
	}
}
