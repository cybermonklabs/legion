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

// SettlementReady reports whether the listener settles st, by the listener's own rule (publishable),
// for a reader of the bucket in another package: Dispatch's record watch marks a write that brings no
// settlement. It names no verdict App (WithVerdictApp), which changes the answer only where that App
// is GitHub Actions.
func SettlementReady(st State) bool {
	return publishable(st, "")
}

func readyWithRuns(st State, runs []projectedRun) bool {
	if st.Overflowed || slices.ContainsFunc(runs, projectedRun.holds) || !hasCheckRunID(runs) {
		return false
	}
	for _, suite := range st.Suites {
		if suiteHolds(suite) {
			return false
		}
	}
	return true
}

func membershipGaps(st State, current []projectedRun, verdictApp string) []suiteGap {
	runs := suiteRuns(st, verdictApp)
	gaps := gapsOf(st, runs)
	reasons := map[string]heldReason{}
	for _, gap := range gaps {
		reasons[gap.suite] = gap.reason
	}
	for id, suite := range st.Suites {
		if reason, held := reasons[id]; held && reason != heldSuiteShort {
			continue
		}
		if suite.Status != "completed" || !contracts.GithubSuiteCanHold(suite.AppID) || verdictApp != "" && suite.AppID == verdictApp {
			continue
		}
		if suite.LatestRuns == 0 {
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteUnknown})
		} else if completionOf(st, suite, runs[id]) == completionUnknown {
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteEnd})
		}
	}
	if !knownFailure(st, current) {
		for _, id := range joblessWorkflows(st, runs, verdictApp) {
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteMissing})
		}
	}
	slices.SortStableFunc(gaps, func(a, b suiteGap) int { return strings.Compare(a.suite, b.suite) })
	return gaps
}

func joblessWorkflows(st State, runs map[string][]*Check, verdictApp string) []string {
	if verdictApp == contracts.GithubActionsAppID {
		return nil
	}
	var suites []string
	for id, facts := range st.SuiteFacts {
		_, held := st.Suites[id]
		_, ended := readTime(attemptOf(facts, newestAttemptOf(st, id, nil)).EndedAt)
		if !held && !ended && len(runs[id]) == 0 && len(facts.Attempts) > 0 {
			suites = append(suites, id)
		}
	}
	return suites
}

func (s State) lacksAnAttempt(verdictApp string) bool {
	runs := suiteRuns(s, verdictApp)
	for id, suite := range s.Suites {
		if suite.Status == "completed" && contracts.GithubSuiteCanHold(suite.AppID) && (verdictApp == "" || suite.AppID != verdictApp) &&
			(completionOf(s, suite, runs[id]) != completionOwn || lacksAttempt(s, suite, runs[id])) {
			return true
		}
	}
	return len(joblessWorkflows(s, runs, verdictApp)) > 0
}

func lacksAttempt(st State, suite Suite, runs []*Check) bool {
	n, jobs := newestAttemptOf(st, suite.ID, runs), 0
	ended, told := readTime(attemptOf(st.SuiteFacts[suite.ID], n).EndedAt)
	for _, run := range runs {
		if postedRun(run) {
			continue
		}
		if started, _ := startOf(run); told && started.After(ended) {
			return true
		}
		if inAttempt(st, run, n) {
			jobs++
		}
	}
	return suite.LatestRuns > 0 && jobs > suite.LatestRuns
}

func knownFailure(st State, runs []projectedRun) bool {
	for _, status := range st.Statuses {
		if statusFailed(status.State) {
			return true
		}
	}
	return slices.ContainsFunc(runs, func(run projectedRun) bool {
		return failedCheck(*run.Check) && !hiddenMergeRun(st, run.Check)
	})
}

func publishable(st State, verdictApp string) bool {
	runs := observedRuns(st, currentRuns(st))
	return readyWithRuns(st, runs) && len(membershipGaps(st, runs, verdictApp)) == 0 && (st.RefusedHash == "" || st.RefusedHash != st.Hash())
}

type completion int

const (
	completionOwn completion = iota
	completionUnknown
	completionLater
)

func countedEmpty(st State, suite Suite, runs []*Check) bool {
	if suite.AppID != contracts.GithubActionsAppID || suite.LatestRuns != countedNoRuns {
		return false
	}
	jobs := slices.DeleteFunc(slices.Clone(runs), postedRun)
	return heldInAttempt(st, suite.ID, newestAttemptOf(st, suite.ID, jobs), jobs) > 0
}

func completionOf(st State, suite Suite, runs []*Check) completion {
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

func gapsOf(st State, runs map[string][]*Check) []suiteGap {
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

func suiteRuns(st State, verdictApp string) map[string][]*Check {
	runs := map[string][]*Check{}
	for _, run := range distinctRuns(st) {
		if run.SuiteID != "" && run.CheckRunID != 0 && contracts.GithubSuiteCanHold(run.AppID) && (verdictApp == "" || run.AppID != verdictApp) {
			runs[run.SuiteID] = append(runs[run.SuiteID], run)
		}
	}
	return runs
}

func placedAttempt(st State, run *Check) int {
	if postedRun(run) {
		return 0
	}
	return cmp.Or(run.RunAttempt, st.JobAttempts[run.CheckRunID])
}

func inAttempt(st State, run *Check, n int) bool {
	return n == 1 || placedAttempt(st, run) == n
}

func attemptOfSuite(st *State, next *Suite) {
	if next.Status == "completed" {
		next.CompletedAttempt = newestAttempt(*st, next.ID)
	}
}

func keepSuiteCounts(next *Suite, current Suite) {
	if !sameInstant(current.ObservedAt, next.ObservedAt) {
		return
	}
	next.ObservedAt = current.ObservedAt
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
	members := map[checkRunID]bool{}
	var copies, noSuite []Check
	for run := range st.eachRun() {
		switch run.SuiteID {
		case suiteID:
			members[run.CheckRunID] = run.CheckRunID != 0
			copies = append(copies, run)
		case "":
			noSuite = append(noSuite, run)
		}
	}
	for _, run := range noSuite {
		if members[run.CheckRunID] {
			copies = append(copies, run)
		}
	}
	return newestAttemptOf(st, suiteID, joinedCopies(copies))
}

func newestAttemptOf(st State, suiteID string, runs []*Check) int {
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

func postedRun(run *Check) bool {
	return run.AppID == contracts.GithubActionsAppID && contracts.GithubPostedRunURL(run.URL)
}

func knownJob(st State, run *Check) bool {
	return placedAttempt(st, run) > 0 || contracts.GithubJobRunURL(run.URL, uint64(run.CheckRunID))
}

func mayBeJob(run *Check) bool {
	return run.AppID == contracts.GithubActionsAppID && !postedRun(run)
}

func jobRun(st State, run *Check) bool {
	return mayBeJob(run) && !unlinkedRun(st, run)
}

func unlinkedRun(st State, run *Check) bool {
	return run.AppID == contracts.GithubActionsAppID && run.URL == "" && placedAttempt(st, run) == 0
}

func heldInAttempt(st State, suiteID string, n int, runs []*Check) int {
	counted := make(map[checkRunID]bool, len(runs))
	for _, run := range runs {
		if inAttempt(st, run, n) {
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

func completionCurrent(st State, suite Suite, n int, runs []*Check) bool {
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
