package cistore

import (
	"maps"
	"slices"
	"sort"

	"github.com/sjawhar/envoy/cievidence"
)

// category buckets a check into one of the rollup groups.
type category int

const (
	catPassed category = iota
	catFailed
	catRunning
	catQueued
	catCancelled
	catSkipped
)

// classify maps a check's (status, conclusion) to a group.
//
// A completed check is judged by its conclusion's class, the CI evidence contract's one table
// (cievidence.Conclusion.Class): a pass is passed, a fail failed, no result (neutral or skipped)
// skipped and cancelled cancelled. A conclusion GitHub does not document is a fail there, so a
// failure-like new state is not hidden. A completed check whose conclusion has not completed (none,
// pending or waiting) has not finished: it is running, so it holds its head (terminal) and the head
// waits on its end (waitsOnAnEnd), whose read gives GitHub's conclusion. An incomplete check is
// judged by its status; unknown statuses default to queued.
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
		default: // cievidence.ClassFail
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

// name is the name of c's group in a settlement (Summary).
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
// empty checks when none), and `Statuses` and `AllStatuses` alone are left out when the record
// holds none, so consumers see a stable schema.
type Summary struct {
	Kind   string `json:"kind"`
	Repo   string `json:"repo"`
	Number string `json:"number"`
	SHA    string `json:"sha"`
	// CheckRuns is the settlement's attempt set: the latest check-run id per
	// check name, sorted by name, each with GitHub's own conclusion of that run
	// (CheckRunRef.Conclusion). Where two Apps' runs share a name, its entry is
	// the whole run of highest id among them, so a name's id never goes down.
	// Consumers order settlements of one commit by it
	// (within one record per-name ids never decrease) and by each status's
	// created_at (Statuses), then by Generation where neither says which is newer.
	// Consumers name a check by its conclusion word; which group a check is in
	// stays the listener's rule (settledPlacement), so a word a consumer does not
	// know still lands in one group, and a name another App's newest run of failed
	// is in failed whatever its entry's word.
	CheckRuns            []CheckRunRef  `json:"check_runs"`
	Generation           uint64         `json:"generation"`
	Snapshot             string         `json:"snapshot"`
	SupersededSettlement string         `json:"superseded_settlement,omitempty"`
	Failed               StatusGroup    `json:"failed"`
	Running              StatusGroup    `json:"running"`
	Passed               StatusGroup    `json:"passed"`
	Queued               StatusGroup    `json:"queued"`
	Cancelled            StatusGroup    `json:"cancelled"`
	Skipped              StatusGroup    `json:"skipped"`
	FailingChecks        []FailingCheck `json:"failing_checks"`
	// Statuses names each commit status the record holds with its state and GitHub's created_at,
	// in context order, and is left out when the record holds none, so a head with no status
	// settles in the same bytes as before the record held statuses. A status is no check run:
	// check_runs, the groups from failed to skipped and failing_checks name check runs alone, and
	// a check run and a status of one name are two entries. A status has no id, and a record the
	// bucket's TTL removed numbers its settlements afresh when it is written again, so the
	// generation does not order two statuses of one context across such a record: each entry's
	// created_at does, as it orders them in the record (statusMayReplace).
	Statuses []StatusRef `json:"statuses,omitempty"`
	// AllStatuses names each context's newest commit status in any state, pending included, with
	// its link, description and creator, in context order (State.Ext's AllStatuses), and is left
	// out where the record holds none, as a record the build before wrote last holds none.
	// Statuses keeps each context's newest success, failure or error alone, which every deployed
	// reader reads as it did; a reader that does not know this field passes over it.
	AllStatuses []AllStatusRef `json:"all_statuses,omitempty"`
	// ConcludedRuns names each check whose own run concluded skipped while its record keeps an
	// older run of its name that concluded otherwise (Check.Concluded), sorted by name. It is left
	// out when no check keeps one, so every other head settles in the bytes of the release before
	// the field. check_runs, the groups and failing_checks name each check's own run as they did
	// before, so a consumer of the release before, which ignores the field, decides as it did.
	ConcludedRuns []ConcludedRunRef `json:"concluded_runs,omitempty"`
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

// CheckRunRef names one check, its latest GitHub check-run id, and GitHub's own conclusion of
// that run.
type CheckRunRef struct {
	Name string `json:"name"`
	ID   uint64 `json:"id"`
	// Conclusion is the run's conclusion word as GitHub gave it and the record holds it (success,
	// skipped, timed_out, and any word GitHub adds later), passed on as it is so a consumer names
	// the check by GitHub's own word, and left out when the record holds none, as for a run that
	// has not completed. It decides no group: the groups stay the listener's rule (classify).
	Conclusion string `json:"conclusion,omitempty"`
}

// StatusRef names one commit status, its state (success, failure or error) and GitHub's
// created_at as the record keeps it (Status.CreatedAt), GitHub's RFC 3339 text. The snapshot
// (State.Hash) takes the context and the state alone, so a new created_at alone settles nothing.
type StatusRef struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
}

// AllStatusRef names one context's newest commit status in any state (Summary.AllStatuses): its
// context, state (success, failure, error or pending), GitHub's created_at as the record keeps it,
// its link and description, and the login and id of its creator. Each item carries every field.
type AllStatusRef struct {
	Context      string `json:"context"`
	State        string `json:"state"`
	CreatedAt    string `json:"created_at"`
	TargetURL    string `json:"target_url"`
	Description  string `json:"description"`
	CreatorLogin string `json:"creator_login"`
	CreatorID    int64  `json:"creator_id"`
}

// statusFailed reports whether a commit status in state failed: failure and error did, success
// did not.
func statusFailed(state string) bool {
	return state == "failure" || state == "error"
}

// SummaryOf derives the stable checks payload of a record: the settlement the listener publishes
// of it once it settles. Names within each group are sorted; publication owns the settlement
// timestamp and JSON encoding. A consumer that reads a record rather than a settlement, Dispatch's
// merge window reconcile, reads it in this shape, so the record and the settlement are one kind
// of observation, ordered and named by one rule. Each name is in the group settledPlacement gives
// it.
func SummaryOf(s State) Summary {
	return summaryOf(s, settledPlacement(s))
}

// placement is the group a record's check entry of name settles in, and the link of the run that
// puts it there.
type placement func(name string, check Check) (category, string)

// settledPlacement places each check entry of s as this build settles it: a name is failed where
// its entry or another App's newest run of it (State.Ext's OtherRuns) failed, else cancelled where
// either was cancelled, else in its entry's own group (classify), so one App's pass of a name never
// hides another App's failure of it. The link is that of the run that put it there: the entry's,
// unless only another App's run did, then that run's of highest id.
func settledPlacement(s State) placement {
	others := deciding(s)
	return func(name string, check Check) (category, string) {
		own := classify(check)
		other, ok := others[name]
		if !ok || own == catFailed {
			return own, check.URL
		}
		if theirs := classify(other); theirs == catFailed || own != catCancelled {
			return theirs, other.URL
		}
		return own, check.URL
	}
}

// deciding is, for each check name, the run of s's Ext's OtherRuns that can decide the name's
// group over its own entry (settledPlacement): its failed run of highest id, else its cancelled run
// of highest id. A name none of whose other runs failed or was cancelled has none.
func deciding(s State) map[string]Check {
	if s.Ext == nil {
		return nil
	}
	var runs map[string]Check
	for _, run := range s.Ext.OtherRuns {
		category := classify(run)
		if category != catFailed && category != catCancelled {
			continue
		}
		held, ok := runs[run.Name]
		if ok {
			heldCategory := classify(held)
			if heldCategory == catFailed && category != catFailed || heldCategory == category && held.CheckRunID > run.CheckRunID {
				continue
			}
		}
		if runs == nil {
			runs = map[string]Check{}
		}
		runs[run.Name] = run
	}
	return runs
}

// groupsOf is the group of each check name of s as place places it.
func groupsOf(s State, place placement) map[string]category {
	groups := make(map[string]category, len(s.Checks))
	for key, check := range s.Checks {
		name := check.Name
		if name == "" {
			name = key
		}
		groups[name], _ = place(name, check)
	}
	return groups
}

// buildBeforesGroupsDiffer reports whether next, this build's record of a pull request whose
// settlement the build before last published from published (that record as the build before
// wrote it), puts any check name in another group than that settlement did (D13): the build before
// groups a name by its run of highest id alone and a neutral run passed (buildBeforesPlacement).
func buildBeforesGroupsDiffer(published, next State) bool {
	return !maps.Equal(groupsOf(published, buildBeforesPlacement), groupsOf(next, settledPlacement(next)))
}

// buildBeforeClassify is the build before this one's classify, frozen: a word-for-word copy of
// classify in internal/cistore/render.go at 843acbaa181a3a27152f30c7c6799c7d97766d39
// (testdata/main-build/render.go.txt), with only its name changed. It groups a completed run
// concluded neutral, or with no conclusion, passed, and one concluded pending or waiting failed.
// It is used only to compute the groups of a settlement the build before published, to compare
// with this build's (buildBeforesGroupsDiffer, D13); no group, class or settlement this build
// publishes comes from it, since this build groups by the one table of conclusion classes
// (classify). It goes once no record the build before last settled remains.
func buildBeforeClassify(c Check) category {
	if c.Status == "completed" {
		switch c.Conclusion {
		case "failure", "timed_out", "action_required", "startup_failure", "stale":
			return catFailed
		case "cancelled":
			return catCancelled
		case "skipped":
			return catSkipped
		case "neutral", "success", "":
			return catPassed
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

// buildBeforesPlacement places a check entry as the build before does: by its entry alone, in the
// group buildBeforeClassify gives it.
func buildBeforesPlacement(_ string, check Check) (category, string) {
	return buildBeforeClassify(check), check.URL
}

// summaryOf is s's settlement with each check entry in the group place gives it.
func summaryOf(s State, place placement) Summary {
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
			checkRuns = append(checkRuns, CheckRunRef{Name: name, ID: uint64(check.CheckRunID), Conclusion: check.Conclusion})
		}
		category, url := place(name, check)
		groups[category] = append(groups[category], name)
		if category == catFailed {
			failingChecks = append(failingChecks, FailingCheck{Name: name, URL: url})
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
	if contexts := statusContexts(s.Statuses); contexts != nil {
		sum.Statuses = make([]StatusRef, len(contexts))
		for i, name := range contexts {
			status := s.Statuses[name]
			sum.Statuses[i] = StatusRef{Context: name, State: status.State, CreatedAt: status.CreatedAt}
		}
	}
	if s.Ext != nil {
		if contexts := statusContexts(s.Ext.AllStatuses); contexts != nil {
			sum.AllStatuses = make([]AllStatusRef, len(contexts))
			for i, name := range contexts {
				status := s.Ext.AllStatuses[name]
				sum.AllStatuses[i] = AllStatusRef{Context: name, State: status.State, CreatedAt: status.CreatedAt, TargetURL: status.URL,
					Description: status.Description, CreatorLogin: status.CreatorLogin, CreatorID: status.CreatorID}
			}
		}
	}
	if s.EmittedCount > 0 {
		sum.SupersededSettlement = "true"
	}
	return sum
}

// group builds a StatusGroup from a name list: sorted names, explicit count, and
// a non-nil slice so JSON marshals an empty group's checks as [] not null.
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
