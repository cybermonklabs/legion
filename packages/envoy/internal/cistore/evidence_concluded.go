package cistore

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/cievidence"
)

// A pull request's record keeps the concluded run main's #9288 writes (Check.Concluded) for every
// reader of the settled envelope. The evidence record holds no such field: each derivation takes it
// from the readable runs below the name's primary and from the value the record itself carries, the
// one a series that has expired or a writer of the build before may have known of a run the current
// series never saw.

// carriedConflict is a concluded run a pull request's record carried that the series took as a
// second completed observation of its run (takeCarried): its id and its exact conclusion, so two
// conclusions of one class stay two observations.
type carriedConflict struct {
	ID         int64                 `json:"id"`
	Conclusion cievidence.Conclusion `json:"conclusion"`
}

// concludedFor is the concluded run a pull request's record keeps of the name whose primary is
// newest, runs every run of the name value holds and held whether the record projects newest in
// progress (heldPrimary): none where newest concludes; otherwise the higher id of the record's
// carried value and the highest readable run below newest that concludes
// (readableConcludedBelow), as main keeps the higher id (concludedMayReplace). A primary projected
// in progress concludes nothing whatever its own state.
func (value evidenceValue) concludedFor(carried ConcludedRun, runs []cievidence.CheckRun, newest cievidence.CheckRun, held bool) ConcludedRun {
	if !held && concludes(evidenceCheck(newest)) {
		return ConcludedRun{}
	}
	concluded := value.readableConcludedBelow(runs, checkRunID(newest.ID))
	if value.carriable(carried, newest) && carried.CheckRunID > concluded.CheckRunID {
		return carried
	}
	return concluded
}

// carriable reports whether carried, a record's concluded run, may stand as its check's concluded
// run below newest: it names a run below newest that the series holds neither unresolved nor
// guarded, and holds completed with no other conclusion, since the series' own state of the run
// decides it.
func (value evidenceValue) carriable(carried ConcludedRun, newest cievidence.CheckRun) bool {
	if carried.CheckRunID == 0 || int64(carried.CheckRunID) >= newest.ID {
		return false
	}
	i := value.runIndex(int64(carried.CheckRunID))
	if i < 0 {
		return true
	}
	run := value.Record.CheckRuns[i]
	return !value.hidden(run) && (run.Status != cievidence.RunCompleted || run.Conclusion == cievidence.Conclusion(carried.Conclusion))
}

// regainsOnlyDropped reports whether next, the record a write derives from live evidence over
// published, a record an older writer wrote last, differs from it only in values that writer drops
// -- a check's concluded run published lacks, beside schema 2 and Ext, which every such write
// restores -- and returns it to the snapshot published stands at: its claim's where it holds a claim
// of its generation, else its SettledHash. Such a write restores and re-arms nothing, as one that
// restores Ext alone; any other regain, one whose snapshot moved through evidence no write carried
// among them, re-arms as main's does.
func regainsOnlyDropped(published, next State) bool {
	stands := published.SettledHash
	if published.Claim != nil && published.Claim.Generation == published.Generation {
		stands = published.Claim.Hash
	}
	if stands == "" || next.Hash() != stands || len(next.Checks) != len(published.Checks) ||
		!maps.Equal(next.Suites, published.Suites) || !maps.Equal(next.Statuses, published.Statuses) {
		return false
	}
	for name, check := range next.Checks {
		held, ok := published.Checks[name]
		if !ok || held.Concluded != (ConcludedRun{}) {
			if !ok || held != check {
				return false
			}
			continue
		}
		held.Concluded = check.Concluded
		if held != check {
			return false
		}
	}
	return true
}

// takeCarriedFrom takes the concluded run each check of each record of records carries
// (takeCarriedOf) after a change folded its observation, so a completion that arrives in the change
// meets a value it conflicts with in that change. A change asks a read.
func (value *evidenceValue) takeCarriedFrom(records []State, seq uint64) bool {
	changed := false
	for _, st := range records {
		if value.takeCarriedOf(st, seq) {
			changed = true
		}
	}
	if changed {
		value.askForHeldRuns()
	}
	return changed
}

// takeCarriedOf takes the concluded run each check of st carries (takeCarried), in the order of
// the checks' names, and answers whether value changed.
func (value *evidenceValue) takeCarriedOf(st State, seq uint64) bool {
	changed := false
	for _, name := range slices.Sorted(maps.Keys(st.Checks)) {
		if value.takeCarried(st.Checks[name].Concluded, seq) {
			changed = true
		}
	}
	return changed
}

// takeCarried takes carried, a concluded run a record carries, at the version seq where it is a
// second completed observation of its run: the series holds the run completed with another
// conclusion, so the run is unresolved under R3 until a read settles it, or holds it unresolved
// already, beside which the value is one more conflict. Each conflict is kept for the series' life
// (CarriedConflicts) and taken once, also after a read settles the run. A value of a run the series
// does not hold, or holds unfinished, is no observation of it: it only competes as the record's
// concluded run (concludedFor). It answers whether value changed.
func (value *evidenceValue) takeCarried(carried ConcludedRun, seq uint64) bool {
	if carried.CheckRunID == 0 {
		return false
	}
	i := value.runIndex(int64(carried.CheckRunID))
	if i < 0 {
		return false
	}
	run := &value.Record.CheckRuns[i]
	conclusion := cievidence.Conclusion(carried.Conclusion)
	if run.Status != cievidence.RunCompleted || (!run.Unresolved && run.Conclusion == conclusion) || value.keepsCarried(run.ID, conclusion) {
		return false
	}
	entry := carriedConflict{ID: run.ID, Conclusion: conclusion}
	at, _ := slices.BinarySearchFunc(value.CarriedConflicts, entry, compareCarriedConflicts)
	// Clipped, so a trial fold on a clone (accountsFor) never writes into the original's array.
	value.CarriedConflicts = slices.Insert(slices.Clip(value.CarriedConflicts), at, entry)
	if !run.Unresolved {
		run.Unresolved, run.Seq = true, seq
	}
	return true
}

// keepsCarried reports whether value kept the carried conclusion of the run id (takeCarried).
func (value evidenceValue) keepsCarried(id int64, conclusion cievidence.Conclusion) bool {
	_, found := slices.BinarySearchFunc(value.CarriedConflicts, carriedConflict{ID: id, Conclusion: conclusion}, compareCarriedConflicts)
	return found
}

func compareCarriedConflicts(a, b carriedConflict) int {
	if a.ID != b.ID {
		if a.ID < b.ID {
			return -1
		}
		return 1
	}
	switch {
	case a.Conclusion < b.Conclusion:
		return -1
	case a.Conclusion > b.Conclusion:
		return 1
	}
	return 0
}
