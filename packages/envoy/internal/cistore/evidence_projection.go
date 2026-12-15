package cistore

import (
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// pullFields is what a pull request's record takes from the head's evidence record
// (evidenceValue.pullFields): its checks, suites and statuses, each entry as the build before's fold
// of the same runs writes it, and its Ext.
type pullFields struct {
	checks   map[string]Check
	suites   map[string]Suite
	statuses map[string]Status
	ext      RecordExt
}

// pullFields is the evidence fields of a pull request's record, current, from value:
//
//   - checks: for each name, the whole run of highest check-run id (cievidence.NewestRunOfName) as
//     the build before's entry (evidenceCheck), its App id included, and current's MergeWindow mark
//     while the run's id is current's, else the mark firstMark gives a run new to the record
//     (Store.mergeWindowRun), as applyCheckRun marks one; and current's entry of a name no run
//     holds that has no check-run id, which the evidence record cannot key and the build before
//     keeps as it is. An entry whose run has not concluded, or that the record projects in
//     progress, keeps as its concluded run the higher id of the run current carries and the highest
//     readable run of its name below it that concludes (Check.Concluded, concludedFor); an entry
//     that concluded keeps none;
//   - Ext's OtherRuns: for a name two or more Apps' runs share, each App's newest run of it other
//     than that one;
//   - each run value holds unresolved or guarded (hidden), in checks and in OtherRuns, in progress
//     with no conclusion, and a name's entry so too where heldPrimary holds it: while any App's
//     newest run of the name is hidden, or under the whole-read or in-series hold
//     (projectedCheck), so no settlement of either build passes the name;
//   - Ext's UnresolvedRuns: the id of each run checks or OtherRuns projects that value holds
//     unresolved or guarded, in order, with no conclusion of it;
//   - suites: each suite value holds a state of, as recordSuite writes it;
//   - statuses: each context's newest terminal status, and Ext's AllStatuses each context's newest
//     status in any state with its creator, each keeping current's ObservedAt while it is current's
//     status, else taking now;
//   - Ext's EvidenceSeq: value's sequence.
//
// A map with no entry is nil, as the build before writes a record with none.
func (value evidenceValue) pullFields(current State, now int64, firstMark func(name, appID string) bool) pullFields {
	var fields pullFields
	byName := map[string][]cievidence.CheckRun{}
	for _, run := range value.Record.CheckRuns {
		byName[run.Name] = append(byName[run.Name], run)
	}
	for name, runs := range byName {
		newest, _ := cievidence.NewestRunOfName(runs, name)
		byApp := map[int64]cievidence.CheckRun{}
		for _, run := range runs {
			if held, ok := byApp[run.AppID]; !ok || run.ID > held.ID {
				byApp[run.AppID] = run
			}
		}
		for _, run := range byApp {
			if value.hidden(run) {
				fields.ext.UnresolvedRuns = append(fields.ext.UnresolvedRuns, checkRunID(run.ID))
			}
		}
		masked := value.heldPrimary(name, runs, newest)
		check := projectedCheck(newest, masked)
		check.Concluded = value.concludedFor(current.Checks[name].Concluded, runs, newest, masked)
		if held, ok := current.Checks[name]; ok && held.CheckRunID == check.CheckRunID {
			check.MergeWindow = held.MergeWindow
		} else {
			check.MergeWindow = firstMark(name, check.AppID)
		}
		if fields.checks == nil {
			fields.checks = map[string]Check{}
		}
		fields.checks[name] = check
		for _, run := range byApp {
			if run.ID != newest.ID {
				fields.ext.OtherRuns = append(fields.ext.OtherRuns, projectedCheck(run, value.hidden(run)))
			}
		}
	}
	for name, check := range current.Checks {
		if _, ok := fields.checks[name]; !ok && check.CheckRunID == 0 {
			if fields.checks == nil {
				fields.checks = map[string]Check{}
			}
			fields.checks[name] = check
		}
	}
	slices.SortFunc(fields.ext.OtherRuns, compareChecks)
	slices.Sort(fields.ext.UnresolvedRuns)
	for id, suite := range value.Suites {
		if suite.Status == "" {
			continue
		}
		if fields.suites == nil {
			fields.suites = map[string]Suite{}
		}
		fields.suites[id] = suite.Suite
	}
	fields.statuses = statusEntries(value.TerminalStatuses, current.Statuses, now)
	if len(value.Record.Statuses) > 0 {
		fields.ext.AllStatuses = make(map[string]NewestStatus, len(value.Record.Statuses))
		for _, status := range value.Record.Statuses {
			kept, ok := current.Statuses[status.Context]
			if ext := derivedExt(current.Ext); ext != nil {
				var newest NewestStatus
				newest, ok = ext.AllStatuses[status.Context]
				kept = newest.Status
			}
			fields.ext.AllStatuses[status.Context] = NewestStatus{Status: statusEntry(status, kept, ok, now), CreatorLogin: status.CreatorLogin, CreatorID: status.CreatorID}
		}
	}
	fields.ext.EvidenceSeq = value.Seq
	return fields
}

// statusEntries is each status of statuses as a record's entry, keyed by context (statusEntry).
func statusEntries(statuses []cievidence.Status, held map[string]Status, now int64) map[string]Status {
	if len(statuses) == 0 {
		return nil
	}
	entries := make(map[string]Status, len(statuses))
	for _, status := range statuses {
		kept, ok := held[status.Context]
		entries[status.Context] = statusEntry(status, kept, ok, now)
	}
	return entries
}

// statusEntry is status as a record's entry: kept, the record's entry of its context where ok,
// with its ObservedAt, where kept is the same status, and one observed at now otherwise.
func statusEntry(status cievidence.Status, kept Status, ok bool, now int64) Status {
	entry := Status{Context: status.Context, State: string(status.State), CreatedAt: formatEvidenceTime(status.CreatedAt), URL: status.TargetURL, Description: status.Description}
	observed := kept.ObservedAt
	kept.ObservedAt = 0
	if ok && kept == entry {
		entry.ObservedAt = observed
		return entry
	}
	entry.ObservedAt = now
	return entry
}

// formatEvidenceTime is t as GitHub writes a time, "" for none.
func formatEvidenceTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339Nano)
}

// heldListing is the listing st keeps (State.Ext's Listing): for a record the build before wrote,
// which keeps none, the record itself, named by its mark's time, else its last event.
func heldListing(st State) *Listing {
	if ext := derivedExt(st.Ext); ext != nil {
		if ext.Listing == nil {
			return nil
		}
		listing := *ext.Listing
		return &listing
	}
	at := st.WebhookAt
	if at == 0 {
		at = st.LastEventAt
	}
	return &Listing{By: listedByRecord, At: at}
}

// settlementFrom is the write of a pull request's record from value, the head's evidence record
// (writeHead), keeping every field the build before's record holds and following its rules:
//
//   - A record derived from a newer evidence record (Ext's EvidenceSeq above value's) changes
//     nothing: a write that lost its race never takes a record back.
//   - A record holding what value lacks, or holds at an earlier state (accountsFor), which another
//     writer wrote since the bridge read it, changes nothing and sets stale, so writeHead bridges it
//     before it writes.
//   - Its checks, suites and statuses become value's (pullFields), its Ext too. Ordinary CI changes
//     re-arm the record, clear SettledHash and stamp LastEventAt. App-only check changes,
//     listing-only suite changes and status metadata changes re-arm nothing. A marked merge-window
//     run replacing no run or a marked window run re-arms only a settled record, keeping SettledHash:
//     the snapshot excludes it, so a waiting claim keeps its one request and an already-verified
//     snapshot needs no new request (resettles). Where the write passes the record's bound, value's
//     statuses give way as State.giveWay says (atBounds): the newest status of each context
//     first, which the build before's record never holds, then every status.
//   - On a record the build before wrote last, which holds no Ext, Ext and schema 2 come back with
//     no change of an entry: the write re-arms nothing and moves no generation (State.restored),
//     unless the build before last settled the record (marked, SettledEmitted) and this build's
//     groups of it differ from the build before's (buildBeforesGroupsDiffer): then it re-arms the
//     record and clears SettledHash, so the next claim takes the next generation and publishes this
//     build's settlement of the same check-run ids, which every reader takes as newer (D13). The
//     quiet period does not start again, since no evidence changed. That holds where value was
//     active evidence before the write; where it was none, the bridge guarded every run of the
//     record (Option X, bridgeRecord), which projects each in progress, a change of an entry that
//     re-arms the record once.
//
// The listing a write names the pull request by (listing, nil for none) replaces the record's own
// where it comes from another source, or where the record is written anyway. Only the listener
// first-marks window runs (Store.mergeWindowRun); no claim ID or settled hash is made here.
// The publishing mark of the record's generation and snapshot (RecordExt.Publishing) is
// kept while the write re-arms nothing, whether or not a claim stands, and dropped by a re-arm,
// which moves the generation it marked (rearm); a record whose Ext holds the mark alone is one the
// build before wrote last (derivedExt). A record that holds nothing, of a head value holds nothing
// of, is not made.
func (s *Store) settlementFrom(value evidenceValue, listing *Listing, stale *bool) func(*State) bool {
	return func(st *State) bool {
		held := derivedExt(st.Ext)
		if held != nil && held.EvidenceSeq > value.Seq {
			return false
		}
		if !value.accountsFor(*st) {
			*stale = true
			return false
		}
		now := s.clock.Now().UnixMilli()
		next := value.pullFields(*st, now, s.mergeWindowRun)
		if st.giveWay >= newestGiveWay {
			next.ext.AllStatuses = nil
		}
		if st.giveWay == statusesGiveWay {
			next.statuses = nil
		}
		if len(next.checks) == 0 && len(next.suites) == 0 && len(next.statuses) == 0 && len(next.ext.AllStatuses) == 0 &&
			held == nil && len(st.Checks) == 0 && len(st.Suites) == 0 && len(st.Statuses) == 0 {
			return false
		}
		next.ext.Listing = heldListing(*st)
		if listing != nil && (next.ext.Listing == nil || next.ext.Listing.By != listing.By) {
			next.ext.Listing = listing
		}
		checksRearm, checksWindow, checksWrite := diffChecks(st.Checks, next.checks)
		suitesRearm, suitesWrite := diffSuites(st.Suites, next.suites)
		statusesRearm, statusesWrite := diffStatuses(st.Statuses, next.statuses)
		extRearm, extWrite := diffExt(held, next.ext)
		rearms := checksRearm || suitesRearm || statusesRearm || extRearm
		if !rearms && !checksWindow && !checksWrite && !suitesWrite && !statusesWrite && !extWrite {
			return false
		}
		if listing != nil {
			next.ext.Listing = listing
		}
		restoring := held == nil
		published := *st
		st.Checks, st.Suites, st.Statuses = next.checks, next.suites, next.statuses
		ext := next.ext
		if published.Ext != nil && published.Ext.Publishing != nil && published.markStands(published.Hash()) {
			ext.Publishing = published.Ext.Publishing
		}
		st.Ext = &ext
		if rearms && restoring && regainsOnlyDropped(published, *st) {
			rearms = false
		}
		switch {
		case rearms:
			rearm(st)
			st.SettledHash = ""
			st.LastEventAt = now
			st.Ext.Publishing = nil
			st.restored = false
		case restoring && published.SettledEmitted && buildBeforesGroupsDiffer(published, *st):
			rearm(st)
			st.SettledHash = ""
			st.Ext.Publishing = nil
			st.restored = false
		default:
			if checksWindow {
				if st.SettledEmitted {
					rearm(st)
					st.Ext.Publishing = nil
				}
				st.LastEventAt = now
			}
			if restoring {
				st.restored = true
			}
		}
		return true
	}
}

// diffChecks distinguishes window-only changes because they do not invalidate a waiting claim's
// verified CI snapshot. An App-only restoration must not restart the quiet period either;
// a Concluded change still differs after that App is removed, as it does in applyCheckRun.
func diffChecks(current, next map[string]Check) (rearms, window, writes bool) {
	for name, check := range next {
		held, ok := current[name]
		switch {
		case ok && held == check:
		case ok && sameBesidesApp(held, check):
			writes = true
		case check.MergeWindow && (!ok || held.MergeWindow):
			window = true
		default:
			rearms = true
		}
	}
	for name := range current {
		if _, ok := next[name]; !ok {
			rearms = true
		}
	}
	return rearms, window, writes
}

func sameBesidesApp(a, b Check) bool {
	a.AppID = b.AppID
	return a == b
}

// diffSuites is how next's suites differ from current's: rearms where a suite is made, gone or
// changed in more than its listing (NoPullRequest), as recordSuite re-arms; writes where only its
// listing changed.
func diffSuites(current, next map[string]Suite) (rearms, writes bool) {
	for id, suite := range next {
		held, ok := current[id]
		switch {
		case !ok:
			rearms = true
		case held == suite:
		default:
			relisted := held
			relisted.NoPullRequest = suite.NoPullRequest
			if relisted == suite {
				writes = true
			} else {
				rearms = true
			}
		}
	}
	for id := range current {
		if _, ok := next[id]; !ok {
			rearms = true
		}
	}
	return rearms, writes
}

// diffStatuses is how next's statuses differ from current's: rearms where a context is made, gone
// or in another state, as recordStatus re-arms; writes where only its time, link or description
// changed.
func diffStatuses(current, next map[string]Status) (rearms, writes bool) {
	for name, status := range next {
		held, ok := current[name]
		switch {
		case !ok:
			rearms = true
		case held == status:
		case held.State != status.State:
			rearms = true
		default:
			writes = true
		}
	}
	for name := range current {
		if _, ok := next[name]; !ok {
			rearms = true
		}
	}
	return rearms, writes
}

// diffExt is how next differs from current, a record's Ext: on a record without one (the build
// before wrote it last) next is written back and re-arms nothing (settlementFrom); otherwise a
// change of the snapshot's own entries (an OtherRuns entry's id, status or conclusion, a context
// whose newest status is not terminal and its state) re-arms, and any other change, the marker
// (UnresolvedRuns) among them, is written.
func diffExt(current *RecordExt, next RecordExt) (rearms, writes bool) {
	if current == nil {
		return false, true
	}
	if !slices.EqualFunc(current.OtherRuns, next.OtherRuns, func(a, b Check) bool {
		return a.Name == b.Name && a.CheckRunID == b.CheckRunID && a.Status == b.Status && a.Conclusion == b.Conclusion
	}) || !maps.Equal(newestUnfinished(current.AllStatuses), newestUnfinished(next.AllStatuses)) {
		return true, true
	}
	writes = !slices.Equal(current.OtherRuns, next.OtherRuns) || !maps.Equal(current.AllStatuses, next.AllStatuses) ||
		!slices.Equal(current.UnresolvedRuns, next.UnresolvedRuns) || current.EvidenceSeq != next.EvidenceSeq ||
		!equalListings(current.Listing, next.Listing)
	return false, writes
}

// newestUnfinished is the state of each context of all whose newest status is not terminal, which
// the snapshot takes (State.snapshot).
func newestUnfinished(all map[string]NewestStatus) map[string]string {
	states := map[string]string{}
	for name, status := range all {
		if !contracts.TerminalStatusState(status.State) {
			states[name] = status.State
		}
	}
	return states
}

func equalListings(a, b *Listing) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
