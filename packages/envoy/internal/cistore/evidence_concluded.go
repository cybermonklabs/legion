package cistore

import (
	"context"
	"encoding/json"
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
// published, a record an older writer wrote last, only restores what that writer drops: it differs
// from published in no field the writer still writes (onlyDroppedDiffer), and its whole snapshot,
// Concluded included, is the one published stands at (standsAt). Such a write restores and re-arms
// nothing, as one that restores Ext alone; any other regain, one whose snapshot moved through
// evidence no write carried among them, re-arms as main's does.
func regainsOnlyDropped(published, next State) bool {
	stands := standsAt(published)
	return stands != "" && next.Hash() == stands && onlyDroppedDiffer(published, next)
}

// standsAt is the snapshot st stands at: its claim's where it holds a claim of its generation, else
// its SettledHash; the 843acbaa writer keeps both. It is empty where st stands at none.
func standsAt(st State) string {
	if st.Claim != nil && st.Claim.Generation == st.Generation {
		return st.Claim.Hash
	}
	return st.SettledHash
}

// onlyDroppedDiffer reports whether next differs from published, a record an older writer wrote
// last, in no field that writer still writes: its suites and statuses are published's, and each of
// its checks is published's but for a concluded run published lacks. Schema and Ext, which such a
// writer drops too, are not compared.
func onlyDroppedDiffer(published, next State) bool {
	if len(next.Checks) != len(published.Checks) || !maps.Equal(next.Suites, published.Suites) || !maps.Equal(next.Statuses, published.Statuses) {
		return false
	}
	for name, check := range next.Checks {
		held, ok := published.Checks[name]
		if !ok {
			return false
		}
		if held.Concluded == (ConcludedRun{}) {
			held.Concluded = check.Concluded
		}
		if held != check {
			return false
		}
	}
	return true
}

// droppedUnderClaim reports whether a record of generation and snapshot hash holds claim at its
// generation and stands apart from the claim's snapshot: the mark of a write that moved the
// snapshot and not the generation, as an older writer's write that drops values it does not know
// leaves it (repairDropped).
func droppedUnderClaim(claim *SettlementClaim, generation uint64, hash string) bool {
	return claim != nil && claim.Generation == generation && claim.Hash != hash
}

// droppedRestore is st, a record an older writer wrote last over a claim of its generation, with
// the values that writer drops (Concluded, schema 2 and Ext) restored from value, the head's live
// evidence, and whether that restore keeps the claim: value is active (Seq above 0) and accounts
// for st; the write from value (settlementFrom) re-arms nothing, changes no field an older writer
// still writes (onlyDroppedDiffer) and makes st's whole snapshot the claim's as the claim stores it;
// and value gates none of its completed entries (gatesPublish), so its UnresolvedRuns hold every run
// the evidence requires and no unresolved or guarded run passes. The restore keeps st's claim,
// generation, times, settled and verify fields and any publishing mark st holds, and makes no mark
// st lacks.
func (s *Store) droppedRestore(value evidenceValue, st State) (State, bool) {
	if value.Seq == 0 || st.Claim == nil || st.Claim.Generation != st.Generation || derivedExt(st.Ext) != nil || !value.accountsFor(st) {
		return State{}, false
	}
	restored, stale := st, false
	if !s.settlementFrom(value, nil, &stale)(&restored) || stale || !restored.restored ||
		restored.Hash() != st.Claim.Hash || !onlyDroppedDiffer(st, restored) || value.gatesPublish(restored) {
		return State{}, false
	}
	restored.Ext.Publishing = nil
	if st.Ext != nil {
		restored.Ext.Publishing = st.Ext.Publishing
	}
	return restored, true
}

// repairDropped is the one store-owned repair of values an older writer dropped from key's record
// under a claim of its generation (droppedRestore), which the verify wait (checkVerify), takeover,
// renewal and reclaim (settle) and publish (publish) apply before they refuse the claim, and
// MarkSettled inside its compare-and-swap. It reads the record and the head's evidence from the
// streams' leaders within RecordWait, commits no evidence version and writes through no bridge.
// Where the restore holds it writes the restored record at the revision it read, moving no
// generation (State.restored), and puts it in the cache. It answers the record the leader holds
// after it -- the one it wrote, or the one it read where it wrote nothing -- with its revision, and
// whether it wrote: the caller rebuilds its view of the record from that answer, not from its copy,
// and applies its own exact predicates to it. A write that lost its race is an error, so the caller
// looks again later without dropping or reclaiming the claim.
func (s *Store) repairDropped(key string) (State, uint64, bool, error) {
	if s.repairHook != nil {
		s.repairHook(key)
	}
	ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	kv, epoch := s.watcher.Handle()
	entry, err := kv.GetFromLeader(ctx, key)
	if err != nil {
		return State{}, 0, false, err
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		return State{}, 0, false, err
	}
	if !droppedUnderClaim(st.Claim, st.Generation, st.Hash()) || derivedExt(st.Ext) != nil {
		return st, entry.Revision(), false, nil
	}
	value, _, err := s.readEvidence(ctx, cievidence.Head{Owner: st.Owner, Repo: st.Repo, SHA: st.SHA})
	if err != nil {
		return State{}, 0, false, err
	}
	restored, ok := s.droppedRestore(value, st)
	if !ok {
		return st, entry.Revision(), false, nil
	}
	buf, err := sealRecord(key, &restored, true, st.Hash(), st.Generation)
	if err != nil {
		// Past its bound the restored record is not written: the claim keeps its refusal.
		return st, entry.Revision(), false, nil
	}
	revision, err := kv.UpdateWithin(ctx, key, buf, entry.Revision())
	if err != nil {
		return State{}, 0, false, err
	}
	s.putWritten(epoch, key, restored, revision)
	return restored, revision, true, nil
}

// restoreDroppedAt is MarkSettled's restore (droppedRestore) of *state, the record its
// compare-and-swap read, which holds the claim published was settled under at its generation and
// stands apart from its snapshot: where restoring only the values an older writer dropped returns it
// to published's snapshot, *state becomes the restored record, so the mark settles it at the hash it
// published. value holds the head's evidence once read, across the swap's retries.
func (s *Store) restoreDroppedAt(state *State, published State, value **evidenceValue) error {
	if !s.evidence.Opened() || !droppedUnderClaim(state.Claim, state.Generation, state.Hash()) || state.Claim.Hash != published.Claim.Hash {
		return nil
	}
	if *value == nil {
		ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
		defer cancel()
		read, _, err := s.readEvidence(ctx, cievidence.Head{Owner: state.Owner, Repo: state.Repo, SHA: state.SHA})
		if err != nil {
			return err
		}
		*value = &read
	}
	if restored, ok := s.droppedRestore(**value, *state); ok {
		*state = restored
	}
	return nil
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
