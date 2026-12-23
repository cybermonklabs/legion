package cistore

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// heldReason is why a suite that can hold its head (contracts.GithubSuiteCanHold) keeps the head
// from settling though each of its check runs finished (suiteGaps), as the held line names it
// (logHeld): one of heldSuiteMissing, heldSuiteShort and heldSuiteRunning.
type heldReason string

const (
	// heldSuiteMissing: a run the record holds names the suite, and the record holds no copy of
	// it. GitHub sends a GitHub Actions suite's completed delivery to every App, and its requested
	// one to Actions alone, so the record holds such a suite only once it completed.
	heldSuiteMissing heldReason = "run's suite missing"
	// heldSuiteShort: the suite completed, and the record holds fewer check runs of its newest
	// attempt than GitHub counted in it (Suite.LatestRuns): a run's delivery was lost.
	heldSuiteShort heldReason = "suite short of its runs"
	// heldSuiteRunning: the suite's completion is of an attempt older than its newest one, so the
	// newest attempt still runs, as far as the record knows (completionCurrent).
	heldSuiteRunning heldReason = "suite's newest attempt running"
)

// suiteGap is one suite of a head that is not whole, and why.
type suiteGap struct {
	suite  string
	reason heldReason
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

// HeldOnlyForSuites reports whether st is ready to settle by every rule but the whole-suite one,
// and held by that one alone (suitesWhole, read with no verdict App): every run ended, and a
// GitHub Actions suite of the head is missing, short of its runs, or of an earlier attempt. The
// listener settles such a record once the missing fact arrives, by GitHub's own order (a suite's
// completed delivery comes after its last run's) or by a repair answer, so a reader that acts on
// the listener's settlement waits for it, as it waits through the listener's quiet period. It is
// exported for Dispatch's record watch, which marks no issue for such a write.
func HeldOnlyForSuites(st State) bool {
	return readyButSuites(st) && !suitesWhole(st, "")
}

// settlementReady is SettlementReady with the runs of verdictApp needing no suite (suitesWhole):
// the store's own reading, with its WithVerdictApp.
func settlementReady(st State, verdictApp string) bool {
	return readyButSuites(st) && suitesWhole(st, verdictApp)
}

// readyButSuites is every rule of settlementReady but the whole-suite one: the record is not
// overflowed, every check it holds is terminal, one check has a run id, and no suite holds it
// (suiteHolds).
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

// suitesWhole reports whether every suite of st that can hold its head is whole: suiteGaps finds
// none. verdictApp is the configured verdict App (WithVerdictApp), whose runs need no suite: the
// webhook route records none of its suites (contracts.VerdictAppsOwnSuite). settlementReady
// settles no head that fails it.
func suitesWhole(st State, verdictApp string) bool {
	return len(suiteGaps(st, verdictApp)) == 0
}

// suiteGaps names, sorted by suite id, each suite of st that can hold its head and is not whole:
//
//   - a run the record holds names it, and the record holds no copy of it (heldSuiteMissing);
//   - it completed, and its completion is of an attempt older than its newest (heldSuiteRunning,
//     completionCurrent), which needs a newest attempt past the first;
//   - it completed, and the record holds fewer check runs of its newest attempt than
//     Suite.LatestRuns (heldSuiteShort, heldInAttempt).
//
// Runs of other Apps, runs of verdictApp (suitesWhole), and runs that name no suite or have no id,
// count for none. A suite whose observation gave no count is short of nothing.
func suiteGaps(st State, verdictApp string) []suiteGap {
	runs := suiteRuns(st, verdictApp)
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

// suiteRuns is every run st holds of a suite that can hold its head, in Checks or in Runs, under its
// suite's id, each run id once. A run that names no suite, has no id, or is another App's or
// verdictApp's is left out.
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

// placedAttempt is the attempt of its suite's workflow run that run is placed in: the one a repair
// answer placed it in (Check.RunAttempt), else the one a workflow_job delivery of its job gave
// (State.JobAttempts), and 0 where neither did.
func placedAttempt(st State, run Check) int {
	return cmp.Or(run.RunAttempt, st.JobAttempts[run.CheckRunID])
}

// attemptOfSuite writes, on a suite the record is about to take completed, the newest attempt the
// record knows of it (newestAttempt), which completionCurrent reads; a suite in any other status
// names no attempt.
func attemptOfSuite(st *State, next *Suite) {
	if next.Status == "completed" {
		next.CompletedAttempt = newestAttempt(*st, next.ID)
	}
}

// keepSuiteCounts keeps, on a suite the record takes again at the same updated_at as the one it
// holds, the runs that one counted where the new observation counts none, and the larger of their
// completed attempts: the same observation taken again states no new fact of the suite, only that
// the record may know a later attempt of it now (applySuite).
func keepSuiteCounts(next *Suite, current Suite) {
	if current.ObservedAt != next.ObservedAt {
		return
	}
	next.LatestRuns = cmp.Or(next.LatestRuns, current.LatestRuns)
	next.CompletedAttempt = max(next.CompletedAttempt, current.CompletedAttempt)
}

// mergeNotes folds st's job attempts and dropped runs into merged, which the merge of every record
// of one commit holds together: the larger attempt of each job, and every dropped run of each
// suite, sorted and each id once (MergeStates).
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

// newestAttempt is the newest attempt the record knows of the suite suiteID (newestAttemptOf): the
// attempt applySuite writes a completion of (Suite.CompletedAttempt).
func newestAttempt(st State, suiteID string) int {
	var runs []Check
	for run := range st.eachRun() {
		if run.SuiteID == suiteID {
			runs = append(runs, run)
		}
	}
	return newestAttemptOf(st, suiteID, runs)
}

// newestAttemptOf is the newest attempt the record knows of the suite suiteID, whose runs are runs:
// the newest of the workflow-run attempts that name the suite (SuiteFacts.Attempts), the attempts
// its runs and its dropped runs are placed in, and 1.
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

// heldInAttempt is how many check runs of attempt n of the suite suiteID the record holds, runs
// being the suite's runs (suiteRuns), each id once: every run and every dropped run of the suite
// for attempt 1, and from attempt 2 on only those placed in n (placedAttempt). Names count for
// nothing: one name can have runs in two attempts, and an attempt can hold a name twice.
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

// completionCurrent reports whether suite's completion is that of its newest attempt n (past the
// first), runs being the suite's runs. A completion GitHub updated before attempt n started is an
// earlier attempt's, and one updated after it is attempt n's. At an equal second, or where either
// time does not read, it is attempt n's only where the record took it once it knew of attempt n
// (Suite.CompletedAttempt) and no run placed in attempt n started or completed after it.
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

// attemptStart is the first start any write gave attempt n of facts' workflow run, and whether it
// has one that reads.
func attemptStart(facts SuiteFacts, n int) (time.Time, bool) {
	for _, attempt := range facts.Attempts {
		if attempt.Number == n {
			return readTime(attempt.StartedAt)
		}
	}
	return time.Time{}, false
}

// readTime reads an RFC 3339 time, and whether it read.
func readTime(at string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, at)
	return t, err == nil
}
