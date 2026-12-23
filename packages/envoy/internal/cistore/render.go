package cistore

import (
	"cmp"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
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

// StatusGroup is the per-status view: an explicit count plus the full sorted
// list of check names in that status (nothing is collapsed).
type StatusGroup struct {
	Count  int      `json:"count"`
	Checks []string `json:"checks"`
}

// FailingCheck identifies a failed check and its GitHub URL.
type FailingCheck struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Summary is the JSON checks notification body. Every check-run group is always present (count 0,
// empty checks when none), and `Statuses` alone is left out when the record holds none, so
// consumers see a stable schema.
type Summary struct {
	Kind                 string            `json:"kind"`
	Repo                 string            `json:"repo"`
	Number               string            `json:"number"`
	SHA                  string            `json:"sha"`
	CheckRuns            []CheckRunRef     `json:"check_runs"`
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
	CheckRunsByApp       []CheckRunRef     `json:"check_runs_by_app,omitempty"`
}

// ConcludedRunRef names a check's concluded run (Check.Concluded): the check's name, the run's id,
// GitHub's conclusion word of that run, and the name of the group the listener's rule (classify)
// puts that run in, which a consumer decides by as it decides by the groups: passed, failed,
// cancelled, or skipped for a neutral run, which classify groups skipped and which is no skipped
// run here (concludes).
type ConcludedRunRef struct {
	Name       string `json:"name"`
	ID         uint64 `json:"id"`
	Conclusion string `json:"conclusion"`
	Group      string `json:"group"`
}

// CheckRunRef names one check, its latest GitHub check-run id, GitHub's own conclusion of that
// run, and the App that posted it.
type CheckRunRef struct {
	Name       string `json:"name"`
	ID         uint64 `json:"id"`
	Conclusion string `json:"conclusion,omitempty"`
	AppID      uint64 `json:"app_id,omitempty"`
}

func checkAppID(check Check) uint64 {
	return appIDNumber(check.AppID)
}

func appIDNumber(app string) uint64 {
	if !contracts.IsGithubAppID(app) {
		return 0
	}
	id, err := strconv.ParseUint(app, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func checkRunsByApp(s State, runs []CheckRunRef) []CheckRunRef {
	if len(s.ChecksByApp) == 0 {
		return nil
	}
	type key struct {
		name string
		app  uint64
	}
	newest := make(map[key]CheckRunRef, len(runs))
	keep := func(ref CheckRunRef) {
		if held, found := newest[key{ref.Name, ref.AppID}]; !found || ref.ID > held.ID {
			newest[key{ref.Name, ref.AppID}] = ref
		}
	}
	for _, ref := range runs {
		keep(ref)
	}
	for name, byApp := range s.ChecksByApp {
		for app, run := range byApp {
			keep(CheckRunRef{Name: name, ID: uint64(run.CheckRunID), Conclusion: run.Conclusion, AppID: appIDNumber(app)})
		}
	}
	if len(newest) == len(runs) {
		return nil
	}
	refs := slices.Collect(maps.Values(newest))
	slices.SortFunc(refs, func(a, b CheckRunRef) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.AppID, b.AppID))
	})
	return refs
}

// StatusRef names one commit status, its state (success, failure or error) and GitHub's
// created_at as the record keeps it (Status.CreatedAt), GitHub's RFC 3339 text. The snapshot
// (State.Hash) takes the context and the state alone, so a new created_at alone settles nothing.
type StatusRef struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
}

func statusFailed(state string) bool {
	return state == "failure" || state == "error"
}

// SummaryOf derives the stable checks payload of a record: the settlement the listener publishes
// of it once it settles. Names within each group are sorted; publication owns the settlement
// timestamp and JSON encoding. A consumer that reads a record rather than a settlement, Dispatch's
// merge window reconcile, reads it in this shape, so the record and the settlement are one kind
// of observation, ordered and named by one rule.
func SummaryOf(s State) Summary {
	groups := map[category][]string{}
	failingChecks := make([]FailingCheck, 0)
	checkRuns := make([]CheckRunRef, 0)
	var concludedRuns []ConcludedRunRef
	for key, check := range s.Checks {
		name := check.Name
		if name == "" {
			name = key
		}
		if check.CheckRunID > 0 {
			checkRuns = append(checkRuns, CheckRunRef{Name: name, ID: uint64(check.CheckRunID), Conclusion: check.Conclusion, AppID: checkAppID(check)})
		}
		category := classify(check)
		groups[category] = append(groups[category], name)
		if category == catFailed {
			failingChecks = append(failingChecks, FailingCheck{Name: name, URL: check.URL})
		}
		if check.Status == "completed" && cievidence.Conclusion(check.Conclusion).RanNothing() && check.Concluded != (ConcludedRun{}) {
			concluded := Check{Status: "completed", Conclusion: check.Concluded.Conclusion}
			concludedRuns = append(concludedRuns, ConcludedRunRef{Name: name, ID: uint64(check.Concluded.CheckRunID), Conclusion: check.Concluded.Conclusion, Group: classify(concluded).name()})
		}
	}
	sort.Slice(failingChecks, func(i, j int) bool {
		if failingChecks[i].Name == failingChecks[j].Name {
			return failingChecks[i].URL < failingChecks[j].URL
		}
		return failingChecks[i].Name < failingChecks[j].Name
	})
	sort.Slice(checkRuns, func(i, j int) bool { return checkRuns[i].Name < checkRuns[j].Name })
	sort.Slice(concludedRuns, func(i, j int) bool { return concludedRuns[i].Name < concludedRuns[j].Name })
	failed := group(groups[catFailed])
	sum := Summary{
		Kind:          "checks",
		Repo:          s.Owner + "/" + s.Repo,
		Number:        s.Number,
		SHA:           s.SHA,
		CheckRuns:     checkRuns,
		Generation:    s.Generation,
		Snapshot:      s.Hash(),
		Failed:        failed,
		Running:       group(groups[catRunning]),
		Passed:        group(groups[catPassed]),
		Queued:        group(groups[catQueued]),
		Cancelled:     group(groups[catCancelled]),
		Skipped:       group(groups[catSkipped]),
		FailingChecks: failingChecks,
		ConcludedRuns: concludedRuns,
	}
	sum.CheckRunsByApp = checkRunsByApp(s, checkRuns)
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
	return sum
}

func group(names []string) StatusGroup {
	if names == nil {
		names = []string{}
	}
	sort.Strings(names)
	return StatusGroup{Count: len(names), Checks: names}
}

// FailedChecks names every check the settlement puts in its failed or cancelled group, and every
// commit status in failure or error, sorted and each once: a check run and a status of one name
// are one name here. Which group a run is in stays the listener's classification (classify),
// unknown future conclusions included.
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
