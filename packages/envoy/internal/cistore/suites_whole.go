package cistore

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

type heldReason string

const (
	heldSuiteMissing heldReason = "run's suite missing"
	heldSuiteShort   heldReason = "suite short of its runs"
	heldSuiteRunning heldReason = "suite's newest attempt running"
	heldSuiteUnknown heldReason = "suite's run count unknown"
	heldSuiteEnd     heldReason = "completion of suite's newest attempt unknown"
)

const (
	countedNoRuns    = -1
	completionMargin = 2 * time.Second
)

type suiteGap struct {
	suite   string
	reason  heldReason
	attempt int
}

// SettlementReady reports whether st can settle: every check it holds is terminal, one check has
// a run id, no suite holds it (suiteHolds), every suite that can hold it is whole (suitesWhole),
// and the record holds every check of its commit, which an overflowed one does not. It is exported
// for a reader of the bucket in another package, and reads one run of each name and no verdict App.
// The listener's own rule differs both ways: it also holds a head for a run of a repeated name, for
// a finished suite whose run count GitHub never gave or whose completion is not known to be its
// newest attempt's (completionOf), and, while no run or status of the commit failed and no run was
// cancelled, for a workflow that has started and has neither a run nor its suite's completion on record;
// and where its verdict App is GitHub Actions (WithVerdictApp) it settles some records this calls not ready.
func SettlementReady(st State) bool {
	return namesReady(st) && suitesWhole(st)
}

func namesReady(st State) bool {
	runs := make([]projectedRun, 0, len(st.Checks))
	for _, check := range st.Checks {
		runs = append(runs, projectedRun{Check: check})
	}
	return readyWithRuns(st, runs)
}

func readyWithRuns(st State, runs []projectedRun) bool {
	if st.Overflowed || waitsOnRun(runs) || !hasCheckRunID(runs) {
		return false
	}
	for _, suite := range st.Suites {
		if suiteHolds(suite) {
			return false
		}
	}
	return true
}

func suitesWhole(st State) bool {
	return len(suiteGaps(st)) == 0
}

func membershipGaps(st State, current []projectedRun, verdictApp string) []suiteGap {
	runs := suiteRuns(st, verdictApp)
	gaps := gapsOf(st, runs)
	short := map[string]bool{}
	for _, gap := range gaps {
		short[gap.suite] = true
	}
	for id, suite := range st.Suites {
		if short[id] || suite.Status != "completed" || !contracts.GithubSuiteCanHold(suite.AppID) || verdictApp != "" && suite.AppID == verdictApp {
			continue
		}
		if suite.LatestRuns == 0 {
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteUnknown})
		} else if completionOf(st, suite, runs[id]) == completionUnknown {
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteEnd})
		}
	}
	if verdictApp != contracts.GithubActionsAppID && !knownFailure(st, current) {
		for id, facts := range st.SuiteFacts {
			if _, held := st.Suites[id]; !held && len(runs[id]) == 0 && len(facts.Attempts) > 0 {
				gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteMissing})
			}
		}
	}
	slices.SortFunc(gaps, func(a, b suiteGap) int { return strings.Compare(a.suite, b.suite) })
	return gaps
}

func knownFailure(st State, runs []projectedRun) bool {
	for _, status := range st.Statuses {
		if statusFailed(status.State) {
			return true
		}
	}
	return slices.ContainsFunc(runs, func(run projectedRun) bool {
		return failedCheck(run.Check) && !hiddenMergeRun(st, run.Check)
	})
}

func publishable(st State, verdictApp string) bool {
	runs := observedRuns(st, currentRuns(st))
	return readyWithRuns(st, runs) && len(membershipGaps(st, runs, verdictApp)) == 0
}

type completion int

const (
	completionOwn completion = iota
	completionUnknown
	completionLater
)

func countedEmpty(st State, suite Suite, runs []Check) bool {
	if suite.AppID != contracts.GithubActionsAppID || suite.LatestRuns != countedNoRuns {
		return false
	}
	jobs := slices.DeleteFunc(slices.Clone(runs), postedRun)
	return heldInAttempt(st, suite.ID, newestAttemptOf(st, suite.ID, jobs), jobs) > 0
}

func completionOf(st State, suite Suite, runs []Check) completion {
	n, empty := newestAttemptOf(st, suite.ID, runs), countedEmpty(st, suite, runs)
	if n == 1 && !empty {
		return completionOwn
	}
	facts := st.SuiteFacts[suite.ID]
	completed, read := readTime(suite.ObservedAt)
	ended, known := readTime(attemptOf(facts, n).EndedAt)
	if !read || !known {
		return completionUnknown
	}
	for _, attempt := range facts.Attempts {
		if at, earlier := readTime(attempt.EndedAt); attempt.Number < n && earlier && at.Equal(completed) {
			return completionUnknown
		}
	}
	if _, told := readTime(attemptOf(facts, n-1).EndedAt); completed.Before(ended) && (n > 1 && !told || completed.Before(ended.Add(-completionMargin))) {
		return completionUnknown
	}
	if empty && completed.After(ended) {
		return completionLater
	}
	return completionOwn
}

func suiteGaps(st State) []suiteGap {
	return gapsOf(st, suiteRuns(st, ""))
}

func gapsOf(st State, runs map[string][]Check) []suiteGap {
	var gaps []suiteGap
	for id := range runs {
		if _, held := st.Suites[id]; !held {
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteMissing})
		}
	}
	for id, suite := range st.Suites {
		if suite.Status != "completed" || !contracts.GithubSuiteCanHold(suite.AppID) {
			continue
		}
		n := newestAttemptOf(st, id, runs[id])
		switch {
		case n > 1 && !completionCurrent(st, suite, n, runs[id]):
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteRunning})
		case heldInAttempt(st, id, n, runs[id]) < suite.LatestRuns:
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteShort, attempt: n})
		}
	}
	slices.SortFunc(gaps, func(a, b suiteGap) int { return strings.Compare(a.suite, b.suite) })
	return gaps
}

func shortReruns(gaps []suiteGap) []string {
	var suites []string
	for _, gap := range gaps {
		if gap.reason != heldSuiteShort {
			return nil
		}
		if gap.attempt > 1 {
			suites = append(suites, gap.suite)
		}
	}
	return suites
}

func suiteRuns(st State, verdictApp string) map[string][]Check {
	runs := map[string][]Check{}
	seen := map[checkRunID]bool{}
	for run := range st.eachRun() {
		if run.SuiteID == "" || run.CheckRunID == 0 || !contracts.GithubSuiteCanHold(run.AppID) ||
			(verdictApp != "" && run.AppID == verdictApp) || seen[run.CheckRunID] {
			continue
		}
		seen[run.CheckRunID] = true
		runs[run.SuiteID] = append(runs[run.SuiteID], run)
	}
	return runs
}

func placedAttempt(st State, run Check) int {
	if postedRun(run) {
		return 0
	}
	return cmp.Or(run.RunAttempt, st.JobAttempts[run.CheckRunID])
}

func attemptOfSuite(st *State, next *Suite) {
	if next.Status == "completed" {
		next.CompletedAttempt = newestAttempt(*st, next.ID)
	}
}

func keepSuiteCounts(next *Suite, current Suite) {
	if current.ObservedAt != next.ObservedAt {
		return
	}
	next.LatestRuns = cmp.Or(next.LatestRuns, current.LatestRuns)
	next.CompletedAttempt = max(next.CompletedAttempt, current.CompletedAttempt)
}

func mergeNotes(merged *State, st State) {
	for job, attempt := range st.JobAttempts {
		if merged.JobAttempts == nil {
			merged.JobAttempts = map[checkRunID]int{}
		}
		merged.JobAttempts[job] = max(merged.JobAttempts[job], attempt)
	}
	for suite, ids := range st.DroppedRuns {
		if merged.DroppedRuns == nil {
			merged.DroppedRuns = map[string][]checkRunID{}
		}
		all := append(slices.Clone(merged.DroppedRuns[suite]), ids...)
		slices.Sort(all)
		merged.DroppedRuns[suite] = slices.Compact(all)
	}
}

func newestAttempt(st State, suiteID string) int {
	var runs []Check
	for run := range st.eachRun() {
		if run.SuiteID == suiteID {
			runs = append(runs, run)
		}
	}
	return newestAttemptOf(st, suiteID, runs)
}

func newestAttemptOf(st State, suiteID string, runs []Check) int {
	n := 1
	for _, attempt := range st.SuiteFacts[suiteID].Attempts {
		n = max(n, attempt.Number)
	}
	for _, run := range runs {
		n = max(n, placedAttempt(st, run))
	}
	for _, id := range st.DroppedRuns[suiteID] {
		n = max(n, st.JobAttempts[id])
	}
	return n
}

func postedRun(run Check) bool {
	return run.AppID == contracts.GithubActionsAppID && contracts.GithubPostedRunURL(run.URL)
}

func heldInAttempt(st State, suiteID string, n int, runs []Check) int {
	counted := map[checkRunID]bool{}
	for _, run := range runs {
		if n == 1 || placedAttempt(st, run) == n {
			counted[run.CheckRunID] = true
		}
	}
	for _, id := range st.DroppedRuns[suiteID] {
		if n == 1 || st.JobAttempts[id] == n {
			counted[id] = true
		}
	}
	return len(counted)
}

func completionCurrent(st State, suite Suite, n int, runs []Check) bool {
	completed, completedRead := readTime(suite.ObservedAt)
	start, startRead := readTime(attemptOf(st.SuiteFacts[suite.ID], n).StartedAt)
	if completedRead && startRead {
		if completed.Before(start) {
			return false
		}
		if completed.After(start) {
			return true
		}
	}
	if suite.CompletedAttempt < n {
		return false
	}
	for _, run := range runs {
		if placedAttempt(st, run) != n {
			continue
		}
		for _, at := range [2]string{run.StartedAt, run.CompletedAt} {
			if t, read := readTime(at); read && (!completedRead || t.After(completed)) {
				return false
			}
		}
	}
	return true
}

func attemptOf(facts SuiteFacts, n int) Attempt {
	i := slices.IndexFunc(facts.Attempts, func(attempt Attempt) bool { return attempt.Number == n })
	if i < 0 {
		return Attempt{}
	}
	return facts.Attempts[i]
}

func readTime(at string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, at)
	return t, err == nil
}
