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

type suiteGap struct {
	suite  string
	reason heldReason
}

// SettlementReady reports the legacy terminal-run and whole-suite readiness policy: every current
// run is terminal, one has a run id, no suite holds the head (suiteHolds), every suite that can hold
// it is whole (suitesWhole), and the record has not overflowed. It is exported for readers of the
// bucket in other packages and does not require run-census completeness, which decides only what a
// settlement says of its runs. Listener publication also requires the membership of every suite
// (publishable), the same of the head's records together (headReport), and the quiet-period and
// claim checks. With no verdict App, this rule
// can call a record not ready that a listener whose verdict App is GitHub Actions (WithVerdictApp)
// considers ready.
func SettlementReady(st State) bool {
	return settlementReady(st, "")
}

// HeldOnlyForSuites reports whether st meets the legacy terminal-run readiness policy but fails
// its whole-suite rule (suitesWhole, read with no verdict App): every current run ended, and a
// GitHub Actions suite of the head is missing, short of its runs, or of an earlier attempt.
// It does not test run-census completeness or authorize listener publication. Dispatch's record
// watch uses it to mark no issue for a write that still owes suite evidence. Once that evidence
// arrives, publication still requires the quiet-period and claim checks.
func HeldOnlyForSuites(st State) bool {
	return readyButSuites(st) && !suitesWhole(st, "")
}

func settlementReady(st State, verdictApp string) bool {
	return readyButSuites(st) && suitesWhole(st, verdictApp)
}

func readyButSuites(st State) bool {
	return readyWithRuns(st, observedRuns(st, currentRuns(st)))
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

// membershipGaps are suiteGaps and each completed suite whose first attempt is not known to be whole, since its
// completion gave no count, or counted no run beside one the record holds. A settlement lists each run of the head, so
// the listener publishes none before it holds them; the exported readiness does not ask it.
func membershipGaps(st State, verdictApp string) []suiteGap {
	runs := suiteRuns(st, verdictApp)
	gaps := gapsOf(st, runs)
	for id, suite := range st.Suites {
		if suite.Status != "completed" || !contracts.GithubSuiteCanHold(suite.AppID) || verdictApp != "" && suite.AppID == verdictApp ||
			newestAttemptOf(st, id, runs[id]) > 1 {
			continue
		}
		if suite.LatestRuns == 0 && !(suite.NoRuns && heldInAttempt(st, id, 1, runs[id]) == 0) {
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteUnknown})
		}
	}
	slices.SortFunc(gaps, func(a, b suiteGap) int { return strings.Compare(a.suite, b.suite) })
	return gaps
}

// publishable reports whether a settlement of st can say what each run of its head came to: SettlementReady, and the
// membership of every suite known.
func publishable(st State, verdictApp string) bool {
	return readyButSuites(st) && len(membershipGaps(st, verdictApp)) == 0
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
		case n > 1 && suite.LatestRuns <= 0 || heldInAttempt(st, id, n, runs[id]) < suite.LatestRuns:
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
	if next.LatestRuns == 0 && !next.NoRuns {
		next.LatestRuns, next.NoRuns = current.LatestRuns, current.NoRuns
	}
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
