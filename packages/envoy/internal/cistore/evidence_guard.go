package cistore

import (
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

// The reasons a guard of a run is seeded (seedGuard), which the line that logs a head's new episode
// of guards names (logGuardSeeded).
const (
	// guardByMarker: a pull request's record this build wrote names the run in its marker.
	guardByMarker = "a pull request's record marks the run unresolved"
	// guardByLegacyRecord: the build before wrote the pull request's record last, and the head has
	// no active evidence (Option X).
	guardByLegacyRecord = "a record the build before wrote, with no active evidence"
)

// askGuarded is the read a head owes while it holds a live guard (askForHeldRuns).
const askGuarded = "check run guarded until a read returns it"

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
// unresolved; or a read answer's state of it (its Read, or an equal read in EqualReads).
func (value evidenceValue) proven(id int64) bool {
	if _, ok := value.Guards[id]; ok {
		return true
	}
	if _, ok := value.EqualReads[id]; ok {
		return true
	}
	i := value.runIndex(id)
	return i >= 0 && (value.Record.CheckRuns[i].Unresolved || value.Record.CheckRuns[i].Read != nil)
}

// seedGuard seeds a live guard of the run id, which value's record holds, at the version seq, for
// reason, where the series holds no proof of the run (proven), and answers whether it did.
func (value *evidenceValue) seedGuard(id int64, seq uint64, reason string) bool {
	if value.runIndex(id) < 0 || value.proven(id) {
		return false
	}
	if value.Guards == nil {
		value.Guards = map[int64]runGuard{}
	}
	value.Guards[id] = runGuard{Seq: seq}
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

// guardsCoveredBy reports whether value holds a live guard and boundary, an unreadable answer's,
// covers the version of every one (RecordUnreadable).
func (value evidenceValue) guardsCoveredBy(boundary uint64) bool {
	covered := false
	for _, guard := range value.Guards {
		if !guard.live() {
			continue
		}
		if guard.Seq > boundary {
			return false
		}
		covered = true
	}
	return covered
}

// settleGuards sets the head's guard state after a change at now: LegacyGuardAt where a live guard
// begins an episode, and, where none is live, neither LegacyGuardAt nor LegacyGuardUnreadable.
func (value *evidenceValue) settleGuards(now time.Time) {
	if !value.hasLiveGuard() {
		value.LegacyGuardAt, value.LegacyGuardUnreadable = 0, false
		return
	}
	if value.LegacyGuardAt == 0 {
		value.LegacyGuardAt = max(now.UnixNano(), 1)
	}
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

// logGuardSeeded logs the change of head that began its episode of live guards (changeSource):
// LegacyGuardAt went from 0 to a time. A crash between its commit and this line loses the line,
// as it loses any line logged after a commit; the head's LegacyGuardAt stays.
func (s *Store) logGuardSeeded(head cievidence.Head, value evidenceValue) {
	s.logger.Slog().Info("ci legacy guard seeded", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "reason", value.guardSeeded, "series", value.Series)
}
