package cistore

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// A head can have a record under each spelling its repository's name was written in. One can hold a run, a suite or a
// workflow's facts that no other does, so what a settlement says of the head's runs is read from all of them.

var errUnreadRecord = errors.New("cistore: a record of the head cannot be read")

// siblingsLocked are the keys of the head's other records, those that did not decode included.
func (s *Store) siblingsLocked(key string, head contracts.CIHead) []string {
	var siblings []string
	for sibling := range s.commits[commitKey(head.Owner, head.Repo, head.SHA)] {
		row, kept := s.cache.Get(sibling)
		if sibling != key && kept && row.Number == head.Number && !s.expired(row) {
			siblings = append(siblings, sibling)
		}
	}
	for sibling := range s.unread[strings.ToLower(key)] {
		if sibling != key {
			siblings = append(siblings, sibling)
		}
	}
	return siblings
}

func (s *Store) siblings(key string, head contracts.CIHead) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.siblingsLocked(key, head)
}

func (s *Store) noteUnreadLocked(key string, unread bool) {
	head := strings.ToLower(key)
	if !unread {
		delete(s.unread[head], key)
		if len(s.unread[head]) == 0 {
			delete(s.unread, head)
		}
		return
	}
	if s.unread == nil {
		s.unread = map[string]map[string]struct{}{}
	}
	if s.unread[head] == nil {
		s.unread[head] = map[string]struct{}{}
	}
	s.unread[head][key] = struct{}{}
}

// headRecord reads the record under key as the stream's leader holds it, and refuses with errUnreadRecord one that does
// not decode or that names another head than head, in any case spelling.
func (s *Store) headRecord(ctx context.Context, key string, head contracts.CIHead) (State, bool, error) {
	st, _, _, held, err := leaderRecord(ctx, s.kv(), key)
	if err != nil || !held {
		return State{}, false, err
	}
	return st, true, namesHead(key, st, head)
}

func namesHead(key string, st State, head contracts.CIHead) error {
	if key == Key(st.Owner, st.Repo, st.Number, st.SHA) && st.Number == head.Number && st.SHA == head.SHA &&
		strings.EqualFold(st.Owner, head.Owner) && strings.EqualFold(st.Repo, head.Repo) {
		return nil
	}
	return fmt.Errorf("%w: the one under %s names another head (%s/%s#%s@%s)", errUnreadRecord, key, st.Owner, st.Repo, st.Number, st.SHA)
}

// headReport is what the records of one head say of its runs together.
type headReport struct {
	state State
	view  runView
	// waits says that a run still runs, or a suite's membership is not known, in the records that can still change.
	waits bool
}

// digest changes with what a settlement built from the report says of the head's runs, and with nothing else.
func (r headReport) digest() string {
	h := sha256.New()
	fmt.Fprintf(h, "whole %t\n", r.state.RunsWhole)
	for _, run := range r.view.runs {
		if !run.MergeWindow && !run.MergeBot {
			fmt.Fprintf(h, "run %q %d %q %q %t\n", run.Name, run.CheckRunID, run.Status, run.Conclusion, run.unresolved)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// headReport reads own, the record under key, together with the head's other records. shared is false where it has none.
// A record that cannot be read, or that overflowed and so stopped taking runs, leaves the run list incomplete: what it
// would have said is not known, and no record can be waited on to say it.
func (s *Store) headReport(key string, own State) (report headReport, shared bool, err error) {
	siblings := s.siblings(key, own.head())
	if len(siblings) == 0 {
		return headReport{}, false, nil
	}
	ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	whole := true
	live, all := []State{withLooseRuns(own)}, []State{withLooseRuns(own)}
	for _, sibling := range siblings {
		st, held, err := s.headRecord(ctx, sibling, own.head())
		if errors.Is(err, errUnreadRecord) {
			shared, whole = true, false
			continue
		}
		if err != nil {
			return headReport{}, false, err
		}
		if !held {
			s.mu.Lock()
			s.noteUnreadLocked(sibling, false)
			s.mu.Unlock()
			continue
		}
		shared = true
		if st.Overflowed {
			whole, st.Overflowed = false, false
			all = append(all, withLooseRuns(st))
			continue
		}
		live, all = append(live, withLooseRuns(st)), append(all, withLooseRuns(st))
	}
	if !shared {
		return headReport{}, false, nil
	}
	running := MergeStates(live...)
	report.waits = waitsOnAnEnd(running) || len(membershipGaps(running, s.verdictApp)) > 0
	report.state = MergeStates(all...)
	report.state.RunsWhole = report.state.RunsWhole && whole
	report.view = viewOf(report.state)
	return report, true, nil
}

// withLooseRuns lists an incomplete record's loose runs in Runs, since MergeStates keeps no App row whose App has the
// merged check's newest run.
func withLooseRuns(st State) State {
	if st.RunsWhole {
		return st
	}
	runs := maps.Clone(st.Runs)
	for _, run := range looseRuns(st) {
		if runs == nil {
			runs = map[string][]Check{}
		}
		runs[run.Name] = append(slices.Clip(runs[run.Name]), run)
	}
	st.Runs = runs
	return st
}

// headWaits reports whether the head's records together hold a settlement that the one under key alone would allow.
func (s *Store) headWaits(key string, head contracts.CIHead) (bool, error) {
	if len(s.siblings(key, head)) == 0 {
		return false, nil
	}
	own, _, _, held, err := leaderRecord(context.Background(), s.kv(), key)
	if err != nil || !held {
		return false, err
	}
	report, shared, err := s.headReport(key, own)
	return shared && report.waits, err
}

// rearmOnSiblingNews settles the head's record under key again where its last settlement no longer says what the head's
// records say together: another of them took a run, a workflow's facts or a whole listing since.
func (s *Store) rearmOnSiblingNews(key string, head contracts.CIHead) error {
	if len(s.siblings(key, head)) == 0 {
		return nil
	}
	own, _, _, held, err := leaderRecord(context.Background(), s.kv(), key)
	if err != nil || !held || !own.SettledEmitted {
		return err
	}
	report, shared, err := s.headReport(key, own)
	if err != nil || !shared {
		return err
	}
	if report.digest() == cmp.Or(own.SettledEvidence, headReport{state: own, view: viewOf(own)}.digest()) {
		return nil
	}
	_, _, err = s.casState(key, func(st *State) (bool, error) {
		if !st.SettledEmitted || st.Generation != own.Generation {
			return false, nil
		}
		rearm(st)
		st.LastEventAt = s.clock.Now().UnixMilli()
		return true, nil
	})
	return err
}

// HeadListing is GitHub's whole answer for one head: its check runs, those of them the verdict rule keeps off the record
// (contracts.ReviewerVerdictDecision), which their suites still count, and its completed suites.
type HeadListing struct {
	Runs, Dropped, Suites []contracts.CIObservation
}

func (l HeadListing) of(head contracts.CIHead) error {
	for _, item := range slices.Concat(l.Runs, l.Dropped, l.Suites) {
		if item.Owner != head.Owner || item.Repo != head.Repo || item.Number != head.Number || item.SHA != head.SHA {
			return fmt.Errorf("cistore: a check run or suite of %s/%s#%s@%s in the listing of %s/%s#%s@%s; a listing carries those of its head",
				item.Owner, item.Repo, item.Number, item.SHA, head.Owner, head.Repo, head.Number, head.SHA)
		}
	}
	return nil
}

// RecordHeadRuns folds a whole listing of one head into its requested record, each run ranked as RecordRuns ranks it,
// and marks the record's run list whole (State.RunsWhole), also for a listing of no run. Where a record of the head under
// any case spelling had an incomplete run list, the listing goes into each of them that has not overflowed, with the
// workflow facts and job attempts the others hold; records of other spellings are otherwise unchanged. Each record is one
// compare-and-swap. It reports whether any record changed; an error after a write leaves that write in place. One
// RecordWait bounds the key scan, leader reads and writes together. A listing of another head is refused before any read
// or write. A record under another spelling that cannot be read, or has no room for the listing, is passed over, and
// leaves the head's settlements incomplete (headReport).
func (w *Writer) RecordHeadRuns(ctx context.Context, head contracts.CIHead, listing HeadListing) (bool, error) {
	if err := listing.of(head); err != nil {
		return false, err
	}
	s := w.store
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	asked := Key(head.Owner, head.Repo, head.Number, head.SHA)
	scanned, err := headKeys(ctx, s.clock, s.kv(), head.Number, head.SHA, asked)
	if err != nil {
		return false, err
	}
	var records []State
	askedIncomplete := false
	for _, found := range scanned {
		st, held, err := s.headRecord(ctx, found.Key(), head)
		if errors.Is(err, errUnreadRecord) && found.Key() != asked {
			s.logger.Warn("checks listing passed over a record of the head", slog.String("key", found.Key()), slog.String("error", err.Error()))
			continue
		}
		if err != nil {
			return false, err
		}
		if !held || st.Overflowed {
			continue
		}
		if found.Key() == asked {
			askedIncomplete = !st.RunsWhole
		}
		records = append(records, st)
	}
	var known State
	if len(records) > 1 {
		known = MergeStates(records...)
	}
	fold := s.marked(byRead, func(st *State) bool {
		changed := takeFacts(st, known)
		if !st.RunsWhole {
			st.RunsWhole, st.SettledEmitted = true, false
			bumpGeneration(st)
			st.LastEventAt = s.clock.Now().UnixMilli()
			changed = true
		}
		for _, run := range listing.Runs {
			run.Owner, run.Repo = st.Owner, st.Repo
			changed = s.applyCheckRun(st, run) || changed
		}
		for _, run := range listing.Dropped {
			changed = noteDropped(st, run) || changed
		}
		for _, suite := range listing.Suites {
			changed = s.applySuite(st, suite) || changed
		}
		return changed
	})
	changed := false
	writeAsked := func() error {
		wrote, err := s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", fold)
		changed = changed || wrote
		return err
	}
	// The incomplete records are written last, so a write that fails before them leaves the head owed its listing and
	// the next one tells every record again.
	if !askedIncomplete {
		if err := writeAsked(); err != nil {
			return changed, err
		}
		if !slices.ContainsFunc(records, func(st State) bool { return !st.RunsWhole }) {
			return changed, nil
		}
	}
	slices.SortStableFunc(records, func(a, b State) int { return boolOrder(b.RunsWhole, a.RunsWhole) })
	var refused error
	for _, st := range records {
		if Key(st.Owner, st.Repo, st.Number, st.SHA) == asked {
			continue
		}
		wrote, err := s.writeSibling(ctx, head, st, fold)
		changed = changed || wrote
		if errors.Is(err, bus.ErrTooLarge) {
			refused = err
		} else if err != nil {
			return changed, err
		}
	}
	if askedIncomplete {
		if err := writeAsked(); err != nil {
			return changed, err
		}
	}
	return changed, refused
}

// writeSibling folds a listing of head into found, a record of the head under another spelling of its repository's name,
// unless its run list is no longer as the listing found it: another writer has then brought it a listing or lost it one.
func (s *Store) writeSibling(ctx context.Context, head contracts.CIHead, found State, fold func(*State) bool) (bool, error) {
	var otherHead error
	wrote, err := s.updateHeld(ctx, found.Owner, found.Repo, found.Number, found.SHA, "", func(st *State) bool {
		otherHead = namesHead(Key(found.Owner, found.Repo, found.Number, found.SHA), *st, head)
		return otherHead == nil && !st.Overflowed && st.RunsWhole == found.RunsWhole && fold(st)
	})
	return wrote, cmp.Or(err, otherHead)
}

// takeFacts adds what known holds of the head's workflow runs, job attempts and left-out runs to st, and reports whether
// that changed it.
func takeFacts(st *State, known State) bool {
	changed := false
	for id, facts := range known.SuiteFacts {
		held := st.SuiteFacts[id]
		merged := mergeFacts(held, facts)
		if merged.Name == held.Name && merged.Path == held.Path && merged.Event == held.Event && merged.RunID == held.RunID &&
			merged.Listed == held.Listed && slices.Equal(merged.Attempts, held.Attempts) {
			continue
		}
		if st.SuiteFacts == nil {
			st.SuiteFacts = map[string]SuiteFacts{}
		}
		st.SuiteFacts[id], changed = merged, true
	}
	attempts, dropped := maps.Clone(st.JobAttempts), maps.Clone(st.DroppedRuns)
	mergeNotes(st, known)
	return changed || !maps.Equal(attempts, st.JobAttempts) || !maps.EqualFunc(dropped, st.DroppedRuns, slices.Equal)
}
