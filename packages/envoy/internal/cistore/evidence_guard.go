package cistore

import (
	"cmp"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// An unresolved run is projected in progress with no conclusion, so a pull request's record keeps
// no conclusion the evidence held of it. A record can outlive its head's evidence, and the build
// before can write it, dropping Ext, so this build's next series of the head would take the next
// completion of the run as newer and pass it. The guard keeps that order across both (R3, R6):
//
//   - The marker (RecordExt.UnresolvedRuns) names each run a record projects that the evidence
//     holds unresolved or guarded, with no conclusion of it.
//   - The bridge seeds a live guard of a run at its change's version, where the series holds no
//     proof of the run (proven): for each run a record's marker names, and, where the build before
//     wrote the record last and the head has no active evidence, for every run of the record
//     (Option X). A series made again holds no guard, so each seeds again at that series' version,
//     above the boundary of any read begun before it.
//   - A guarded run projects in progress with no conclusion (projectedCheck), and a completed
//     observation of it makes it unresolved (observeRun).
//   - Only a read answer that returns the run, with a boundary at or above the guard's version,
//     clears the guard (clearGuard).

// The reasons of a head's standing constraints, which the line logging the start LegacyGuardAt
// dates names (logGuardSeeded): a guard's seed (seedGuard), the whole-read hold, and an unresolved
// run.
const (
	// guardByMarker: a pull request's record this build wrote names the run in its marker.
	guardByMarker = "a pull request's record marks the run unresolved"
	// guardByLegacyRecord: the build before wrote the pull request's record last, and the head has
	// no active evidence (Option X).
	guardByLegacyRecord = "a record the build before wrote, with no active evidence"
	// guardByLateRecord: the build before wrote the pull request's record last, and the series first
	// bridges it after its first change, knowing it from no bridge or write of its own (Option X).
	guardByLateRecord = "a record the build before wrote, first bridged after the series' first change"
	// heldByWholeRead: the whole-read hold holds a completed skipped primary (heldPrimary).
	heldByWholeRead = "whole-read hold"
	// heldUnresolved: two completions of a run differ, and no read settled it.
	heldUnresolved = "unresolved"
)

// askGuarded is the read a head owes while it holds a live guard (askForHeldRuns).
const askGuarded = "check run guarded until a read returns it"

// askWholeRead is the read a head owes while its whole-read hold stands (askForHeldRuns).
const askWholeRead = "skipped check held until a whole read after a bridge"

// live reports whether g still guards its run: no read answer cleared it.
func (g runGuard) live() bool {
	return g.Covered == 0
}

// guarded reports whether value holds a live guard of the run id.
func (value evidenceValue) guarded(id int64) bool {
	guard, ok := value.Guards[id]
	return ok && guard.live()
}

// hidden reports whether value holds run unresolved or guarded: every projection of it is in
// progress with no conclusion, so no settlement passes it.
func (value evidenceValue) hidden(run cievidence.CheckRun) bool {
	return run.Unresolved || value.guarded(run.ID)
}

// hasLiveGuard reports whether value holds a live guard of any run.
func (value evidenceValue) hasLiveGuard() bool {
	for _, guard := range value.Guards {
		if guard.live() {
			return true
		}
	}
	return false
}

// runIndex is the index of the run id in value's record, -1 where it holds none.
func (value evidenceValue) runIndex(id int64) int {
	i := sort.Search(len(value.Record.CheckRuns), func(i int) bool { return value.Record.CheckRuns[i].ID >= id })
	if i == len(value.Record.CheckRuns) || value.Record.CheckRuns[i].ID != id {
		return -1
	}
	return i
}

// proven reports whether value's series holds proof of the run id, so no marker and no record of
// the build before seeds a guard of it: a guard record of it, live or cleared; the run held
// unresolved, since a read begun before the version that made it so cannot settle it; or a read
// answer's state of it (its Read, or an equal read in EqualReads) from a read whose boundary is at
// or above version, the version of the constraint the bridge imports. A read begun before that
// version, such as one begun before an expiry and answered after it, is no proof, in whatever
// order its answer and the record arrive.
func (value evidenceValue) proven(id int64, version uint64) bool {
	if _, ok := value.Guards[id]; ok {
		return true
	}
	if read, ok := value.EqualReads[id]; ok && read.Boundary >= version {
		return true
	}
	i := value.runIndex(id)
	if i < 0 {
		return false
	}
	run := value.Record.CheckRuns[i]
	return run.Unresolved || run.Read != nil && run.Read.Boundary >= version
}

// seedGuard seeds a live guard of the run id, which value's record holds, at the version seq, for
// reason, where the series holds no proof of the run from a read at or above version (proven), and
// answers whether it did.
func (value *evidenceValue) seedGuard(id int64, seq uint64, reason string, version uint64) bool {
	if value.runIndex(id) < 0 || value.proven(id, version) {
		return false
	}
	if value.Guards == nil {
		value.Guards = map[int64]runGuard{}
	}
	value.Guards[id] = runGuard{Seq: seq, Why: reason}
	value.guardSeeded = reason
	return true
}

// clearGuard clears the live guard of id when a read answer returns that run and its boundary
// covers the guard's version. The covered entry remains as proof for the life of the series.
func (value *evidenceValue) clearGuard(id int64, boundary uint64) {
	if guard, ok := value.Guards[id]; ok && guard.live() && boundary >= guard.Seq {
		guard.Covered = boundary
		value.Guards[id] = guard
	}
}

// constraintsCoveredBy reports whether value holds a standing constraint -- a live guard, an
// unresolved run or a standing whole-read hold -- and boundary, an unreadable answer's, covers the
// version of every one: each live guard's, each unresolved run's (its Seq, the version that made
// it so), and S1 (BridgedAt) for the hold (RecordUnreadable).
func (value evidenceValue) constraintsCoveredBy(boundary uint64) bool {
	covered := false
	if value.holdStands() {
		if value.BridgedAt > boundary {
			return false
		}
		covered = true
	}
	for _, guard := range value.Guards {
		if !guard.live() {
			continue
		}
		if guard.Seq > boundary {
			return false
		}
		covered = true
	}
	for _, run := range value.Record.CheckRuns {
		if !run.Unresolved {
			continue
		}
		if run.Seq > boundary {
			return false
		}
		covered = true
	}
	return covered
}

// standing is one standing constraint of a head: when it began, in Unix nanoseconds on the store's
// clock, and the reason its line names.
type standing struct {
	at     int64
	reason string
}

// settleGuards sets the head's constraint state after a change at now. It dates each constraint
// that begins in the change -- a live guard (runGuard.At), the whole-read hold where it first holds
// a primary (HoldAt), an unresolved run (UnresolvedAt) -- at now, and lets go the start of each that
// ended. LegacyGuardAt is then the earliest standing start: where that moves it, from 0 as an
// episode begins or past a constraint that ended while another stands, the change names that
// constraint for its line (dated); a constraint that begins while an earlier one stands moves
// nothing. Where none stands, neither LegacyGuardAt nor LegacyGuardUnreadable stays.
func (value *evidenceValue) settleGuards(now time.Time) {
	at := max(now.UnixNano(), 1)
	if value.HoldAt == 0 && value.holdsWholeRead() {
		value.HoldAt = at
	}
	for id, guard := range value.Guards {
		if guard.live() && guard.At == 0 {
			guard.At = at
			value.Guards[id] = guard
		}
	}
	unresolved := map[int64]int64{}
	for _, run := range value.Record.CheckRuns {
		if run.Unresolved {
			unresolved[run.ID] = cmp.Or(value.UnresolvedAt[run.ID], at)
		}
	}
	value.UnresolvedAt = nil
	if len(unresolved) > 0 {
		value.UnresolvedAt = unresolved
	}
	earliest, ok := value.earliestStanding()
	if !ok {
		value.LegacyGuardAt, value.LegacyGuardUnreadable = 0, false
		return
	}
	if value.LegacyGuardAt != earliest.at {
		value.LegacyGuardAt = earliest.at
		value.dated = &earliest
	}
}

// earliestStanding is value's standing constraint of the earliest start, false where none stands.
// Of constraints that began together, a guard names the line before the hold, and the hold before
// an unresolved run; of guards, the run of lowest id.
func (value evidenceValue) earliestStanding() (standing, bool) {
	var earliest standing
	found := false
	take := func(at int64, reason string) {
		if !found || at < earliest.at {
			earliest, found = standing{at, reason}, true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(value.Guards)) {
		if guard := value.Guards[id]; guard.live() {
			take(guard.At, guard.Why)
		}
	}
	if value.HoldAt != 0 {
		take(value.HoldAt, heldByWholeRead)
	}
	for _, id := range slices.Sorted(maps.Keys(value.UnresolvedAt)) {
		take(value.UnresolvedAt[id], heldUnresolved)
	}
	return earliest, found
}

// holdStands reports whether value's whole-read hold stands: it held a primary since its last
// release (HoldAt), or holds one now, in a change settleGuards has not yet dated.
func (value evidenceValue) holdStands() bool {
	return value.HoldAt != 0 || value.holdsWholeRead()
}

// holdsWholeRead reports whether the whole-read hold holds a primary of value: the series bridged a
// record that predates it (BridgedAt), took no whole read since (WholeReadAt), and a name's primary
// completed skipped (skippedPrimary).
func (value evidenceValue) holdsWholeRead() bool {
	if value.BridgedAt == 0 || value.WholeReadAt != 0 {
		return false
	}
	primaries := map[string]cievidence.CheckRun{}
	for _, run := range value.Record.CheckRuns {
		if held, ok := primaries[run.Name]; !ok || run.ID > held.ID {
			primaries[run.Name] = run
		}
	}
	for _, run := range primaries {
		if skippedPrimary(run) {
			return true
		}
	}
	return false
}

// skippedPrimary reports whether run, a name's primary, completed skipped by the state the series
// holds of it: a run the series holds unresolved has no one conclusion, and a display's lower bound
// is queued.
func skippedPrimary(run cievidence.CheckRun) bool {
	return run.Status == cievidence.RunCompleted && !run.Unresolved && run.Conclusion.RanNothing()
}

// heldPrimary reports whether a pull request's record projects newest, the primary of name (its run
// of highest check-run id among runs, which are every run of name value holds), in progress with no
// conclusion:
//
//   - newest, or another App's newest run of name, is unresolved or guarded (hidden), so no
//     settlement of either build passes the name;
//   - the whole-read hold holds it: it completed skipped, and the series bridged a record that
//     predates it with no whole read since (holdsWholeRead), so a lower run that failed may be one
//     the series never saw;
//   - the in-series hold holds it: it completed skipped over a lower run of name that value holds
//     unresolved or guarded, above the highest readable run below it that concludes
//     (readableConcludedBelow), whose conclusion main's fold would name in place of the older one.
//     A hidden run below that concluding run holds nothing.
func (value evidenceValue) heldPrimary(name string, runs []cievidence.CheckRun, newest cievidence.CheckRun) bool {
	byApp := map[int64]cievidence.CheckRun{}
	for _, run := range runs {
		if held, ok := byApp[run.AppID]; !ok || run.ID > held.ID {
			byApp[run.AppID] = run
		}
	}
	for _, run := range byApp {
		if value.hidden(run) {
			return true
		}
	}
	if !skippedPrimary(newest) {
		return false
	}
	if value.BridgedAt != 0 && value.WholeReadAt == 0 {
		return true
	}
	concluded := value.readableConcludedBelow(runs, checkRunID(newest.ID))
	for _, run := range runs {
		if run.Name == name && run.ID < newest.ID && checkRunID(run.ID) > concluded.CheckRunID && value.hidden(run) {
			return true
		}
	}
	return false
}

// readableConcludedBelow is the concluded run main's fold keeps of runs, every run of one name,
// below id, from readable runs alone: the highest-id run that completed with a conclusion other
// than skipped or a class not completed, of those value holds neither unresolved nor guarded. A
// source fact a pull request's record gave, held for its other fields, is one; a display's lower
// bound, queued, is none.
func (value evidenceValue) readableConcludedBelow(runs []cievidence.CheckRun, id checkRunID) ConcludedRun {
	var concluded ConcludedRun
	for _, run := range runs {
		if run.ID <= 0 || checkRunID(run.ID) >= id || value.hidden(run) {
			continue
		}
		if check := evidenceCheck(run); concludes(check) && concludedMayReplace(check, concluded) {
			concluded = check.concludedRun()
		}
	}
	return concluded
}

// observeRun folds an observation of a run (takeRun), and makes a run value guards unresolved at
// seq where the observation is a completion that left it resolved: a later completion alone clears
// no guard, and the run asks a read (askForHeldRuns).
func (value *evidenceValue) observeRun(incoming cievidence.CheckRun, seq uint64) bool {
	changed := value.takeRun(incoming, seq)
	if incoming.Status != cievidence.RunCompleted || !value.guarded(incoming.ID) {
		return changed
	}
	i := value.runIndex(incoming.ID)
	if i < 0 || value.Record.CheckRuns[i].Unresolved {
		return changed
	}
	value.Record.CheckRuns[i].Unresolved, value.Record.CheckRuns[i].Seq = true, seq
	return true
}

// projectedCheck is run as a pull request's record projects it (evidenceCheck): in progress with no
// conclusion where hidden.
func projectedCheck(run cievidence.CheckRun, hidden bool) Check {
	check := evidenceCheck(run)
	if hidden {
		check.Status, check.Conclusion = "in_progress", ""
	}
	return check
}

// gatesPublish is the publish gate (bridgeRead): st, a pull request's record, holds a completed
// entry, of its checks or of its Ext's OtherRuns, whose run value holds unresolved or guarded. Such
// an entry passes or fails a run no read settled, as the build before writes it, so st is written
// again from value, which projects the run in progress, before any claim or publish of it. It is
// kept out of accountsFor: a record written from value holds no such entry, and settlementFrom's
// check that value accounts for the record it writes over would otherwise never hold.
func (value evidenceValue) gatesPublish(st State) bool {
	gated := func(check Check) bool {
		if check.Status != "completed" || check.CheckRunID == 0 {
			return false
		}
		i := value.runIndex(int64(check.CheckRunID))
		return i >= 0 && value.hidden(value.Record.CheckRuns[i])
	}
	for _, check := range st.Checks {
		if gated(check) {
			return true
		}
	}
	if st.Ext != nil && slices.ContainsFunc(st.Ext.OtherRuns, gated) {
		return true
	}
	return false
}

// logGuardSeeded logs the change of head that moved LegacyGuardAt (changeSource): from 0, as the
// head's episode of standing constraints began, or to the start of the earliest constraint still
// standing once the one it dated ended. The line names that constraint's reason and its start
// (since), so a head's latest line dates its oldest standing constraint. A crash between the commit
// and this line loses the line, as it loses any line logged after a commit; LegacyGuardAt stays.
func (s *Store) logGuardSeeded(head cievidence.Head, value evidenceValue) {
	s.logger.Slog().Info("ci legacy guard seeded", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "reason", value.dated.reason,
		"series", value.Series, "since", time.Unix(0, value.dated.at).UTC().Format(time.RFC3339Nano))
}

// logGuardUnreadable logs the change of head that set or cleared LegacyGuardUnreadable
// (changeSource), from the listener or Dispatch, whichever committed it, with the sequence of the
// change: these lines, with each series' end, give the set of unreadable heads.
func (s *Store) logGuardUnreadable(head cievidence.Head, value evidenceValue) {
	state := "clear"
	if value.LegacyGuardUnreadable {
		state = "set"
	}
	s.logger.Slog().Info("ci legacy guard unreadable", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "series", value.Series, "seq", value.Seq, "state", state)
}
