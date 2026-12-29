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
)

type suiteGap struct {
	suite   string
	reason  heldReason
	attempt int
}

// SettlementReady reports whether st can settle: every check it holds is terminal, one check has
// a run id, no suite holds it (suiteHolds), every suite that can hold it is whole (suitesWhole),
// and the record holds every check of its commit, which an overflowed one does not. It is exported
// for a reader of the bucket in another package, which tells a record the listener will settle
// from one it will not by the listener's own rule, read with no verdict App: where the listener's
// verdict App is GitHub Actions (WithVerdictApp), it calls some records not ready that the
// listener settles.
func SettlementReady(st State) bool {
	return settlementReady(st, "")
}

func settlementReady(st State, verdictApp string) bool {
	return readyButSuites(st) && suitesWhole(st, verdictApp)
}

func readyButSuites(st State) bool {
	if st.Overflowed || !terminal(st) || !hasCheckRunID(st) {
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

func suiteGaps(st State, verdictApp string) []suiteGap {
	return suiteGapsOf(st, suiteRuns(st, verdictApp))
}

func suiteGapsOf(st State, runs map[string][]Check) []suiteGap {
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
		case suite.RepairAttempt > 0 && (suite.RepairAttempt != n || !repairCoversChecks(st, suite, n, runs[id])),
			n > 1 && !completionCurrent(st, suite, n, runs[id]):
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteRunning})
		case !suite.coversTrimmedAttempt(n) && heldInAttempt(st, id, n, runs[id]) < suite.LatestRuns:
			gaps = append(gaps, suiteGap{suite: id, reason: heldSuiteShort, attempt: n})
		}
	}
	slices.SortFunc(gaps, func(a, b suiteGap) int { return strings.Compare(a.suite, b.suite) })
	return gaps
}

func (suite Suite) coversTrimmedAttempt(attempt int) bool {
	return suite.TrimmedAttempt > 0 && attempt <= suite.TrimmedAttempt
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

func holdsActionsSuite(st State, id string) bool {
	if suite, ok := st.Suites[id]; ok {
		return contracts.GithubSuiteCanHold(suite.AppID)
	}
	for run := range st.eachRun() {
		if run.SuiteID == id && run.CheckRunID > 0 && contracts.GithubSuiteCanHold(run.AppID) {
			return true
		}
	}
	return false
}

func (s *Store) applyNonActionsSuiteApp(st *State, observation contracts.CIObservation) bool {
	id := observation.SuiteID
	suite := st.Suites[id]
	if st.SettledEmitted || suite.AppID != "" || st.SuiteFacts[id].Known() || !contracts.IsGithubAppID(observation.AppID) {
		return false
	}
	var unknown bool
	for run := range st.eachRun() {
		if run.SuiteID != id || run.CheckRunID == 0 {
			continue
		}
		if placedAttempt(*st, run) > observation.RunAttempt || (run.AppID != "" && run.AppID != observation.AppID) {
			return false
		}
		unknown = unknown || run.AppID == ""
	}
	if !unknown {
		return false
	}
	if st.Suites == nil {
		st.Suites = map[string]Suite{}
	}
	suite.ID, suite.AppID = id, observation.AppID
	st.Suites[id] = suite
	rearm(st)
	st.SettledHash = ""
	st.LastEventAt = s.clock.Now().UnixMilli()
	return true
}

func placedAttempt(st State, run Check) int {
	return cmp.Or(run.RunAttempt, st.JobAttempts[run.CheckRunID])
}

func attemptOfSuite(st *State, next *Suite, repairAttempt int) bool {
	if next.Status != "completed" && repairAttempt == 0 {
		return true
	}
	newest := newestAttempt(*st, next.ID)
	if repairAttempt > 0 && repairAttempt < newest {
		return false
	}
	if next.Status == "completed" {
		next.CompletedAttempt = cmp.Or(repairAttempt, newest)
		next.RepairAttempt = repairAttempt
	}
	return true
}

func keepSuiteCounts(next *Suite, current Suite) {
	if current.ObservedAt == next.ObservedAt {
		next.LatestRuns = cmp.Or(next.LatestRuns, current.LatestRuns)
		if current.CompletedAttempt > next.CompletedAttempt ||
			(current.RepairAttempt > 0 && next.RepairAttempt == 0 && next.Status == current.Status) {
			next.CompletedAttempt, next.RepairAttempt = current.CompletedAttempt, current.RepairAttempt
		}
	}
	next.TrimmedThrough = current.TrimmedThrough
	if current.TrimmedAttempt == 0 || next.Status != "completed" || next.CompletedAttempt > current.TrimmedAttempt {
		return
	}
	if next.LatestRuns > current.LatestRuns {
		next.TrimmedThrough = 0
		return
	}
	next.TrimmedAttempt = current.TrimmedAttempt
	next.LatestRuns = current.LatestRuns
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
	suite := st.Suites[suiteID]
	n := max(1, suite.CompletedAttempt, suite.TrimmedAttempt)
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

func repairCoversChecks(st State, suite Suite, attempt int, runs []Check) bool {
	updated, readUpdated := readTime(suite.ObservedAt)
	for _, run := range runs {
		if run.Status != "completed" || cmp.Or(placedAttempt(st, run), 1) != attempt {
			continue
		}
		if completed, read := readTime(run.CompletedAt); read && (!readUpdated || completed.After(updated)) {
			return false
		}
	}
	return true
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
