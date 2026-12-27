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
)

const countedNoRuns = -1

type suiteGap struct {
	suite  string
	reason heldReason
}

// SettlementReady reports whether st can settle: every check it holds is terminal, one check has
// a run id, no suite holds it (suiteHolds), every suite that can hold it is whole (suitesWhole),
// and the record holds every check of its commit, which an overflowed one does not. It is exported
// for a reader of the bucket in another package, and reads one run of each name and no verdict App.
// The listener's own rule differs both ways: it also holds a head for a run of a repeated name, for
// a finished suite whose run count GitHub never gave and for the head's other records, and where its
// verdict App is GitHub Actions (WithVerdictApp) it settles some records this calls not ready.
func SettlementReady(st State) bool {
	return namesReady(st) && suitesWhole(st, "")
}

// HeldOnlyForSuites reports whether st is ready to settle by every rule but the whole-suite one,
// and held by that one alone (suitesWhole, read with no verdict App): every run ended, and a
// GitHub Actions suite of the head is missing, short of its runs, or of an earlier attempt. The
// listener settles such a record once the missing fact arrives, by GitHub's own order (a suite's
// completed delivery comes after its last run's) or by a repair answer, so a reader that acts on
// the listener's settlement waits for it, as it waits through the listener's quiet period. It is
// exported for Dispatch's record watch, which marks no issue for such a write.
func HeldOnlyForSuites(st State) bool {
	return namesReady(st) && !suitesWhole(st, "")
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

func suitesWhole(st State, verdictApp string) bool {
	return len(suiteGaps(st, verdictApp)) == 0
}

func membershipGaps(st State, verdictApp string) []suiteGap {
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
		if suite.LatestRuns == 0 || suite.LatestRuns == countedNoRuns && heldInAttempt(st, id, newestAttemptOf(st, id, runs[id]), runs[id]) > 0 {
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteUnknown})
		}
	}
	slices.SortFunc(gaps, func(a, b suiteGap) int { return strings.Compare(a.suite, b.suite) })
	return gaps
}

func owesCount(st State, verdictApp string, gaps []suiteGap) bool {
	runs := suiteRuns(st, verdictApp)
	return slices.ContainsFunc(gaps, func(gap suiteGap) bool {
		return gap.reason == heldSuiteUnknown && st.Suites[gap.suite].LatestRuns == 0 &&
			(len(st.SuiteFacts[gap.suite].Attempts) > 0 || slices.ContainsFunc(runs[gap.suite], func(run Check) bool { return placedAttempt(st, run) > 0 }))
	})
}

func publishable(st State, verdictApp string) bool {
	return readyWithRuns(st, observedRuns(st, currentRuns(st))) && len(membershipGaps(st, verdictApp)) == 0
}

func suiteGaps(st State, verdictApp string) []suiteGap {
	return gapsOf(st, suiteRuns(st, verdictApp))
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
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteShort})
		}
	}
	slices.SortFunc(gaps, func(a, b suiteGap) int { return strings.Compare(a.suite, b.suite) })
	return gaps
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
	start, startRead := attemptStart(st.SuiteFacts[suite.ID], n)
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

func attemptStart(facts SuiteFacts, n int) (time.Time, bool) {
	for _, attempt := range facts.Attempts {
		if attempt.Number == n {
			return readTime(attempt.StartedAt)
		}
	}
	return time.Time{}, false
}

func readTime(at string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, at)
	return t, err == nil
}
