package cistore

import (
	"cmp"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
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
// empty checks when none), and `Statuses` alone is left out when the record holds none, so
// consumers see a stable schema.
type Summary struct {
	Kind   string `json:"kind"`
	Repo   string `json:"repo"`
	Number string `json:"number"`
	SHA    string `json:"sha"`
	// CheckRuns is the settlement's attempt set: the latest check-run id per
	// check name, sorted by name, each with GitHub's own conclusion of that run
	// (CheckRunRef.Conclusion). Consumers order settlements of one commit by it
	// (within one record per-name ids never decrease) and by each status's
	// created_at (Statuses), then by Generation where neither says which is newer.
	// The listener groups runs by its classification, including unfamiliar conclusions.
	// A marked Dispatch verification run stays outside the groups while the listener
	// reads marks or the run is unfinished (SummaryOf).
	CheckRuns            []CheckRunRef `json:"check_runs"`
	inNoGroup            []string
	verificationGroup    string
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
	// ConcludedRuns names each check whose own run concluded skipped while its record keeps an
	// older run of its name that concluded otherwise (Check.Concluded), sorted by name. It is left
	// out when no check keeps one, so every other head settles in the bytes of the release before
	// the field. check_runs, the groups and failing_checks name each check's own run as they did
	// before, so a consumer of the release before, which ignores the field, decides as it did.
	ConcludedRuns []ConcludedRunRef `json:"concluded_runs,omitempty"`
	// CheckRunsByApp names the newest run of each check name by each App that the record holds
	// (State.ChecksByApp beside State.Checks), sorted by name and then by App id, each as
	// check_runs names a run. A base branch's rules can take a required check from one App alone,
	// and check_runs names a check by its newest run, which can be another App's, so a consumer
	// that judges such a rule reads that App's run here. It is left out where it would name the
	// runs of check_runs alone, as on a head where every check has runs of one App, so such a head
	// settles in the bytes of the release before the field; a consumer then reads check_runs as
	// each App's newest runs. check_runs, the groups and failing_checks are as without it, each
	// name once, so a consumer of the release before, which ignores the field, decides as it did.
	CheckRunsByApp []CheckRunRef `json:"check_runs_by_app,omitempty"`
	// VerificationApps is nil on older messages; an empty list explicitly disables filtering.
	VerificationApps []string `json:"verification_apps,omitzero"`
	// VerificationUpdates orders verification results for each run ID, independent of the
	// primary run's App and the generation of a different record.
	VerificationUpdates map[uint64]VerificationUpdate `json:"verification_updates,omitempty"`
	// VerificationRecords holds the raw current copies in the window's stored view, not in
	// published settlements. A raw undated pass must not become a non-pass in the next fold.
	VerificationRecords []VerificationResult `json:"verification_records,omitempty"`
}

type VerificationResult struct {
	Run   CheckRunRef        `json:"run"`
	Order VerificationUpdate `json:"order"`
}

// VerificationUpdate carries the facts of one run copy and its record-local generation.
// Repo is the spelling used for the physical CI record, not a window row key.
type VerificationUpdate struct {
	Repo       string `json:"repo"`
	Generation uint64 `json:"generation"`
	ObservedAt string `json:"observed_at,omitempty"`
	UpdatedAt  int64  `json:"updated_at"`
	Unmarked   bool   `json:"unmarked,omitempty"`
}

// Compare orders the results without comparing generations from different records.
func (u VerificationUpdate) Compare(v VerificationUpdate, conclusion, heldConclusion string) int {
	return compareVerificationResults(u.ObservedAt, u.UpdatedAt, conclusion, v.ObservedAt, v.UpdatedAt, heldConclusion)
}

// Dated reports whether GitHub supplied a usable observation time.
func (u VerificationUpdate) Dated() bool {
	return !verificationResultTime(u.ObservedAt).IsZero()
}

// ReadConclusion leaves ordinary CI alone. An undated marked copy cannot satisfy a check,
// and when no dated copy exists the pinned read has no usable conclusion.
func (u VerificationUpdate) ReadConclusion(conclusion string, hasDatedCopy bool) string {
	if !u.Unmarked && !u.Dated() && (verificationMayPass(conclusion) || !hasDatedCopy) {
		return ""
	}
	return conclusion
}

// CompareInRecord orders copies of one run from the same physical record. Within a
// generation the recorder's monotone stamp identifies the latest write. Dated copies
// win over undated copies when stamps tie, including legacy records without a stamp.
// Across records use Compare instead; neither generations nor stamps are a write order there.
func (u VerificationUpdate) CompareInRecord(v VerificationUpdate, conclusion, heldConclusion string) int {
	if order := cmp.Or(cmp.Compare(u.Generation, v.Generation), cmp.Compare(u.UpdatedAt, v.UpdatedAt)); order != 0 {
		return order
	}
	at, heldAt := verificationResultTime(u.ObservedAt), verificationResultTime(v.ObservedAt)
	if order := boolOrder(!at.IsZero(), !heldAt.IsZero()); order != 0 {
		return order
	}
	return compareVerificationResultsAt(at, heldAt, u.ObservedAt, u.UpdatedAt, conclusion, v.ObservedAt, v.UpdatedAt, heldConclusion)
}

// PinnedConclusion removes an undated pass even if the run was recorded without a mark.
// The ordinary CI groups and the raw conclusion are not changed.
func (u VerificationUpdate) PinnedConclusion(conclusion string) string {
	if u.Repo != "" && !u.Dated() && verificationMayPass(conclusion) {
		return ""
	}
	return conclusion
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
	Name string `json:"name"`
	ID   uint64 `json:"id"`
	// Conclusion is the run's conclusion word as GitHub gave it and the record holds it (success,
	// skipped, timed_out, and any word GitHub adds later), passed on as it is so a consumer names
	// the check by GitHub's own word, and left out when the record holds none, as for a run that
	// has not completed. It decides no group: the groups stay the listener's rule (classify).
	Conclusion string `json:"conclusion,omitempty"`
	// AppID is the id of the GitHub App that posted the run (Check.AppID), and is left out where
	// the record names none or one that is no App id (contracts.IsGithubAppID). A base branch's
	// rules can require a check from one App, so a consumer that judges such a rule needs it. The
	// snapshot (State.Hash) leaves it out, so it settles nothing by itself.
	AppID uint64 `json:"app_id,omitempty"`
}

// checkAppID is the App id a check's record names, as CheckRunRef.AppID carries it: 0 for none.
func checkAppID(check Check) uint64 {
	return appIDNumber(check.AppID)
}

// appIDNumber is app, an App id as the record keeps it, as CheckRunRef.AppID carries it: 0 for
// none, and for one that is no App id (contracts.IsGithubAppID).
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

// checkRunsByApp is the newest run of each check name by each App that s holds, as
// Summary.CheckRunsByApp names them: runs, s's check_runs, and the runs of other Apps that s keeps
// beside them (State.ChecksByApp), sorted by name and then by App id, nil where that names no run
// beyond runs. Of two runs of one name whose Apps give one App id, as two that name none do, the
// higher id stands.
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
			if s.ignoresVerificationRun(name, app) {
				continue
			}
			if name == checknames.DispatchVerificationCheck {
				run = s.verificationRead(run)
			}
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

// statusFailed reports whether a commit status in state failed: failure and error did, success
// did not.
func statusFailed(state string) bool {
	return state == "failure" || state == "error"
}

// SummaryOf derives the stable checks payload of a record: the settlement the listener publishes
// of it once it settles. Names within each group are sorted; publication owns the settlement
// timestamp and JSON encoding. A consumer that reads a record rather than a settlement, Dispatch's
// merge window reconcile, reads it in this shape, so the record and the settlement are one kind
// of observation, ordered and named by one rule.
func SummaryOf(s State, readVerificationMarks bool) Summary {
	groups := map[category][]string{}
	failingChecks := make([]FailingCheck, 0)
	checkRuns := make([]CheckRunRef, 0)
	var concludedRuns []ConcludedRunRef
	var inNoGroup []string
	var verificationGroup string
	for key, check := range s.Checks {
		check, admitted := s.readPrimaryCheck(key, check)
		if !admitted {
			continue
		}
		name := check.Name
		if name == "" {
			name = key
		}
		if name == checknames.DispatchVerificationCheck {
			check = s.verificationCheckRead(check)
		}
		if check.CheckRunID > 0 {
			checkRuns = append(checkRuns, CheckRunRef{Name: name, ID: uint64(check.CheckRunID), Conclusion: check.Conclusion, AppID: checkAppID(check)})
		}
		category := classify(check)
		// A disabled writer may never conclude its run. Do not present it as a CI hold.
		if check.Verification && (readVerificationMarks || category == catRunning || category == catQueued) {
			if check.CheckRunID > 0 {
				inNoGroup = append(inNoGroup, name)
			}
			continue
		}
		if name == checknames.DispatchVerificationCheck && check.CheckRunID > 0 {
			verificationGroup = category.name()
		}
		groups[category] = append(groups[category], name)
		if category == catFailed {
			failingChecks = append(failingChecks, FailingCheck{Name: name, URL: check.URL})
		}
		if check.Status == "completed" && cievidence.Conclusion(check.Conclusion).RanNothing() && s.readsConcludedRun(key, check.Concluded) {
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
	sort.Strings(inNoGroup)
	failed := group(groups[catFailed])
	sum := Summary{
		Kind:              "checks",
		Repo:              s.Owner + "/" + s.Repo,
		Number:            s.Number,
		SHA:               s.SHA,
		CheckRuns:         checkRuns,
		inNoGroup:         inNoGroup,
		verificationGroup: verificationGroup,
		Generation:        s.Generation,
		Snapshot:          s.Hash(),
		Failed:            failed,
		Running:           group(groups[catRunning]),
		Passed:            group(groups[catPassed]),
		Queued:            group(groups[catQueued]),
		Cancelled:         group(groups[catCancelled]),
		Skipped:           group(groups[catSkipped]),
		FailingChecks:     failingChecks,
		VerificationApps:  slices.Clone(s.verificationApps),
		ConcludedRuns:     concludedRuns,
	}
	sum.CheckRunsByApp = checkRunsByApp(s, checkRuns)
	const verification = checknames.DispatchVerificationCheck
	if sum.VerificationApps == nil && (s.Checks[verification].CheckRunID != 0 || len(s.ChecksByApp[verification]) != 0) {
		sum.VerificationApps = []string{}
	}
	addVerificationUpdate := func(run AppRun) {
		run = s.verificationRead(run)
		if run.CheckRunID == 0 || !verificationOrderApplies(run) {
			return
		}
		if sum.VerificationUpdates == nil {
			sum.VerificationUpdates = make(map[uint64]VerificationUpdate)
		}
		sum.VerificationUpdates[uint64(run.CheckRunID)] = VerificationUpdate{
			Repo: sum.Repo, Generation: s.Generation, ObservedAt: run.ObservedAt, UpdatedAt: run.VerificationUpdatedAt,
			Unmarked: !run.Verification,
		}
	}
	if check := s.Checks[verification]; !s.ignoresVerificationRun(verification, check.AppID) {
		addVerificationUpdate(check.appRun())
	}
	for app, run := range s.ChecksByApp[verification] {
		if !s.ignoresVerificationRun(verification, app) {
			addVerificationUpdate(run)
		}
	}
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
