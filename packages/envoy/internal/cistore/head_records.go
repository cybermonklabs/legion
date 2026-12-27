package cistore

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

var errUnreadRecord = errors.New("cistore: a record of the head cannot be read")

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

func (s *Store) noteUnreadLocked(key string, stored time.Time) {
	head := strings.ToLower(key)
	if s.unread == nil {
		s.unread = map[string]map[string]int64{}
	}
	if s.unread[head] == nil {
		s.unread[head] = map[string]int64{}
	}
	if _, known := s.unread[head][key]; !known {
		s.markSpellingsChangedLocked(key)
	}
	s.unread[head][key] = 0
	if !stored.IsZero() {
		s.unread[head][key] = stored.UnixMilli()
	}
}

func (s *Store) clearUnreadLocked(key string) {
	head := strings.ToLower(key)
	delete(s.unread[head], key)
	if len(s.unread[head]) == 0 {
		delete(s.unread, head)
	}
}

func (s *Store) forgetUnreadLocked(key string) {
	if _, unread := s.unread[strings.ToLower(key)][key]; !unread {
		return
	}
	s.clearUnreadLocked(key)
	s.markSpellingsChangedLocked(key)
}

func (s *Store) markSpellingsChangedLocked(key string) {
	for spelling := range s.cache.All() {
		if spelling != key && strings.EqualFold(spelling, key) {
			s.markChangedLocked(spelling)
		}
	}
}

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

// OtherRecords is what the head's other records were seen to hold beyond the head's own record, those that still took
// observations (Live) apart from those that had overflowed (Stopped), and the keys of those whose runs were not all known
// (Partial). A record expires on its own, and its loss shows neither that a run ended nor that it was replaced, so what it
// held keeps its part in every later report of the head (headReport). What was not known of it is known only once GitHub's
// whole listing is written into this record or completes that one (RecordHeadRuns, State.Listed): a record made anew under
// its key says nothing of the runs that went. Only the report reads this evidence: in State.Runs and State.Suites it would move the name-level fields, the
// readiness rule and the hash that earlier builds read.
type OtherRecords struct {
	Partial []string    `json:"partial,omitempty"`
	Live    RunEvidence `json:"live,omitzero"`
	Stopped RunEvidence `json:"stopped,omitzero"`
}

// RunEvidence is a set of check runs with the recorded facts that place them: what the projection of current runs reads.
type RunEvidence struct {
	Runs        []Check                 `json:"runs,omitempty"`
	Suites      map[string]Suite        `json:"suites,omitempty"`
	SuiteFacts  map[string]SuiteFacts   `json:"suite_facts,omitempty"`
	JobAttempts map[checkRunID]int      `json:"job_attempts,omitempty"`
	DroppedRuns map[string][]checkRunID `json:"dropped_runs,omitempty"`
}

// IsZero makes an evidence of nothing the same value stored and in memory (omitzero), so a review that learns nothing
// writes nothing.
func (e RunEvidence) IsZero() bool {
	return len(e.Runs) == 0 && len(e.Suites) == 0 && len(e.SuiteFacts) == 0 && len(e.JobAttempts) == 0 && len(e.DroppedRuns) == 0
}

func (e RunEvidence) of(own State) State {
	st := State{Owner: own.Owner, Repo: own.Repo, Number: own.Number, SHA: own.SHA, RunsWhole: true, Runs: map[string][]Check{},
		Suites: e.Suites, SuiteFacts: e.SuiteFacts, JobAttempts: e.JobAttempts, DroppedRuns: e.DroppedRuns}
	for _, run := range e.Runs {
		st.Runs[run.Name] = append(st.Runs[run.Name], run)
	}
	return st
}

func (o *OtherRecords) states(own State) (live, stopped []State) {
	if o == nil {
		return nil, nil
	}
	if !o.Live.IsZero() {
		live = append(live, o.Live.of(own))
	}
	if !o.Stopped.IsZero() {
		stopped = append(stopped, o.Stopped.of(own))
	}
	return live, stopped
}

func (o *OtherRecords) known(stillUnknown map[string]bool) *OtherRecords {
	if o == nil {
		return nil
	}
	left := *o
	left.Partial = slices.DeleteFunc(slices.Clone(o.Partial), func(key string) bool { return !stillUnknown[key] })
	if len(left.Partial) == 0 && left.Live.IsZero() && left.Stopped.IsZero() {
		return nil
	}
	return &left
}

// keepEvidence writes into the record what a report built from an older read of it (read) found of the head's other
// records, and says whether another write changed that evidence since: then the record keeps both. A whole listing since
// that read (State.Listed) answered the doubts that the record held then, but for those it left there because it could
// not read or complete their records. A doubt that the report found first is none of those, and one gone without a listing
// was dropped by a write of an earlier build, which does not know the field: both are kept.
func (s *State) keepEvidence(read State, others *OtherRecords, runsWhole bool) (changed bool) {
	changed = s.RunsWhole != read.RunsWhole || !s.Others.equal(read.Others)
	answered := s.Listed > read.Listed
	if answered && others != nil && read.Others != nil {
		unanswered := *others
		unanswered.Partial = slices.DeleteFunc(slices.Clone(others.Partial), func(key string) bool { return slices.Contains(read.Others.Partial, key) })
		others = &unanswered
	}
	if changed || s.Generation != read.Generation {
		s.Others = s.Others.with(others, *s)
	} else {
		s.Others = others
	}
	if !answered {
		s.RunsWhole = s.RunsWhole && runsWhole
	}
	return changed
}

func (o *OtherRecords) with(others *OtherRecords, own State) *OtherRecords {
	live, stopped := o.states(own)
	moreLive, moreStopped := others.states(own)
	var partial []string
	for _, records := range []*OtherRecords{o, others} {
		if records != nil {
			partial = append(partial, records.Partial...)
		}
	}
	slices.Sort(partial)
	_, both := foldOthers(withLooseRuns(own), slices.Compact(partial), append(live, moreLive...), append(stopped, moreStopped...))
	return both
}

func foldOthers(self State, partial []string, live, stopped []State) (running State, others *OtherRecords) {
	running = MergeStates(append([]State{self}, live...)...)
	rest := OtherRecords{Partial: partial, Live: beyond(self, live), Stopped: beyond(running, stopped)}
	if len(partial) == 0 && rest.Live.IsZero() && rest.Stopped.IsZero() {
		return running, nil
	}
	return running, &rest
}

func (o *OtherRecords) equal(other *OtherRecords) bool {
	a, errA := json.Marshal(o)
	b, errB := json.Marshal(other)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

func beyond(held State, others []State) RunEvidence {
	var rest RunEvidence
	if len(others) == 0 {
		return rest
	}
	seen := MergeStates(others...)
	own := map[checkRunID]Check{}
	for _, run := range slices.Concat(looseRuns(held), distinctRuns(held)) {
		own[run.CheckRunID] = run
	}
	for _, run := range slices.Concat(distinctRuns(seen), looseRuns(seen)) {
		if known, holds := own[run.CheckRunID]; run.CheckRunID == 0 || holds && checkOrder(run, known) <= 0 {
			continue
		}
		run.Concluded, run.BeforeCIOKEnd = ConcludedRun{}, CIOKRun{}
		rest.Runs = append(rest.Runs, run)
	}
	slices.SortFunc(rest.Runs, checkOrderByID)
	rest.Suites = maps.Clone(seen.Suites)
	maps.DeleteFunc(rest.Suites, func(id string, suite Suite) bool {
		known, holds := held.Suites[id]
		return holds && suiteOrder(suite, known) <= 0
	})
	rest.SuiteFacts = maps.Clone(seen.SuiteFacts)
	maps.DeleteFunc(rest.SuiteFacts, func(id string, facts SuiteFacts) bool {
		return sameFacts(mergeFacts(held.SuiteFacts[id], facts), held.SuiteFacts[id])
	})
	rest.JobAttempts = maps.Clone(seen.JobAttempts)
	maps.DeleteFunc(rest.JobAttempts, func(id checkRunID, attempt int) bool { return attempt <= held.JobAttempts[id] })
	for suite, ids := range seen.DroppedRuns {
		added := slices.DeleteFunc(slices.Clone(ids), func(id checkRunID) bool { return slices.Contains(held.DroppedRuns[suite], id) })
		if len(added) > 0 {
			if rest.DroppedRuns == nil {
				rest.DroppedRuns = map[string][]checkRunID{}
			}
			rest.DroppedRuns[suite] = added
		}
	}
	return rest
}

func sameFacts(a, b SuiteFacts) bool {
	return a.Name == b.Name && a.Path == b.Path && a.Event == b.Event && a.RunID == b.RunID && a.Listed == b.Listed && slices.Equal(a.Attempts, b.Attempts)
}

type headReport struct {
	state     State
	view      runView
	digest    string
	others    *OtherRecords
	unheld    []checkRunID
	runsWhole bool
	waits     bool
	owesCount bool
}

func reportAlone(own State) headReport {
	report := headReport{state: own, view: viewOf(own), runsWhole: own.RunsWhole}
	report.digest = digestOf(own, report.view)
	return report
}

func digestOf(st State, view runView) string {
	h := sha256.New()
	fmt.Fprintf(h, "whole %t\n", st.RunsWhole)
	for _, run := range view.runs {
		if !run.MergeWindow && !run.MergeBot {
			fmt.Fprintf(h, "run %q %d %q %q %t\n", run.Name, run.CheckRunID, run.Status, run.Conclusion, run.unresolved)
		}
	}
	for _, id := range unmerged(st, view.superseded) {
		fmt.Fprintf(h, "superseded %d\n", id)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func unmerged(st State, ids []checkRunID) []checkRunID {
	if len(ids) == 0 {
		return nil
	}
	merges := map[checkRunID]bool{}
	for run := range st.eachRun() {
		if run.MergeWindow || run.MergeBot {
			merges[run.CheckRunID] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id checkRunID) bool { return merges[id] })
}

func (s *Store) headReport(key string, own State) (report headReport, shared bool, err error) {
	siblings := s.siblings(key, own.head())
	var told []string
	if own.Others != nil {
		told = own.Others.Partial
		siblings = append(siblings, told...)
	}
	slices.Sort(siblings)
	siblings = slices.Compact(siblings)
	if len(siblings) == 0 && own.Others == nil {
		return headReport{}, false, nil
	}
	ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	self := withLooseRuns(own)
	present := heldIDs(self)
	remembered, stopped := own.Others.states(own)
	var live, overflowed []State
	var partial []string
	for _, sibling := range siblings {
		st, held, err := s.headRecord(ctx, sibling, own.head())
		switch {
		case errors.Is(err, errUnreadRecord):
			partial = append(partial, sibling)
			continue
		case err != nil:
			return headReport{}, false, err
		case !held:
			s.mu.Lock()
			s.clearUnreadLocked(sibling)
			s.mu.Unlock()
			if slices.Contains(told, sibling) {
				self.RunsWhole = false
			}
			continue
		}
		if !st.RunsWhole || st.Overflowed {
			partial = append(partial, sibling)
		} else if slices.Contains(told, sibling) && st.Listed == 0 {
			self.RunsWhole = false
		}
		theirs, theirStopped := st.Others.states(own)
		remembered, stopped = append(remembered, theirs...), append(stopped, theirStopped...)
		st = withLooseRuns(st)
		maps.Copy(present, heldIDs(st))
		if st.Overflowed {
			st.Overflowed = false
			overflowed = append(overflowed, st)
		} else {
			live = append(live, st)
		}
	}
	if len(overflowed) > 0 {
		remembered = []State{beyond(MergeStates(overflowed...), remembered).of(own)}
	}
	live, stopped = append(live, remembered...), append(stopped, overflowed...)
	report.runsWhole = self.RunsWhole
	running, others := foldOthers(self, partial, live, stopped)
	report.others = others
	gaps := membershipGaps(running, s.verdictApp)
	report.waits, report.owesCount = waitsOnAnEnd(running) || len(gaps) > 0, owesCount(running, s.verdictApp, gaps)
	report.state = MergeStates(append([]State{running}, stopped...)...)
	report.state.RunsWhole = self.RunsWhole && len(partial) == 0
	report.view = viewOf(report.state)
	report.digest = digestOf(report.state, report.view)
	for i, run := range report.view.runs {
		if !present[run.CheckRunID] {
			report.view.runs[i].unresolved = true
			report.unheld = append(report.unheld, run.CheckRunID)
		}
	}
	return report, true, nil
}

func heldIDs(st State) map[checkRunID]bool {
	ids := map[checkRunID]bool{}
	for _, run := range slices.Concat(distinctRuns(st), looseRuns(st)) {
		ids[run.CheckRunID] = true
	}
	return ids
}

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

func (s *Store) headWaits(key string, row cachedRecord) (waits, owesCount bool, err error) {
	if !row.others && len(s.siblings(key, row.CIHead)) == 0 {
		return false, false, nil
	}
	own, _, _, held, err := leaderRecord(context.Background(), s.kv(), key)
	if err != nil || !held {
		return false, false, err
	}
	report, _, err := s.headReport(key, own)
	return report.waits, report.owesCount, err
}

func (s *Store) reviewHead(key string, row cachedRecord) error {
	if !row.others && len(s.siblings(key, row.CIHead)) == 0 {
		return nil
	}
	own, _, _, held, err := leaderRecord(context.Background(), s.kv(), key)
	if err != nil || !held || own.Overflowed {
		return err
	}
	alone := reportAlone(own)
	report, shared, err := s.headReport(key, own)
	if err != nil {
		return err
	}
	if !shared {
		report = alone
	}
	news := own.SettledEmitted && (report.digest != cmp.Or(own.SettledDigest, alone.digest) ||
		slices.ContainsFunc(own.SettledUnheld, func(id checkRunID) bool { return !slices.Contains(report.unheld, id) }))
	if !news && report.runsWhole == own.RunsWhole && report.others.equal(own.Others) {
		return nil
	}
	_, _, err = s.editOrStop(key, func(st *State) bool { return !st.Overflowed }, func(st *State) {
		judged := st.SettledEmitted == own.SettledEmitted && st.Generation == own.Generation
		st.keepEvidence(own, report.others, report.runsWhole)
		if news && judged {
			rearm(st)
			st.LastEventAt = s.clock.Now().UnixMilli()
		}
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
// and marks the record's run list whole (State.RunsWhole), also for a listing of no run. It folds the same listing into
// each record that the bucket holds of the head under another spelling of the repository's name, except one that
// overflowed, with the workflow facts and job attempts the others hold. A run that the listing leaves out is not retired.
// Each record is one compare-and-swap, and a record whose run list was incomplete is written after those that were whole.
// It reports whether any record changed; an error after a write leaves that write in place. One
// RecordWait bounds the key scan, leader reads and writes together. A listing of another head is refused before any read
// or write. A record under another spelling that cannot be read is passed over, and one with no room for the
// listing is stopped; either leaves the head's settlements incomplete (headReport).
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
	askedIncomplete, stillUnknown := false, map[string]bool{}
	for _, found := range scanned {
		st, held, err := s.headRecord(ctx, found.Key(), head)
		if errors.Is(err, errUnreadRecord) && found.Key() != asked {
			stillUnknown[found.Key()] = true
			s.logger.Warn("checks listing passed over a record of the head", slog.String("key", found.Key()), slog.String("error", err.Error()))
			continue
		}
		if err != nil {
			return false, err
		}
		if !held || st.Overflowed {
			stillUnknown[found.Key()] = held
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
		changed, answered := takeFacts(st, known), false
		if others := st.Others.known(stillUnknown); !others.equal(st.Others) {
			st.Others, answered = others, true
			bumpGeneration(st)
		}
		if !st.RunsWhole {
			st.RunsWhole, st.SettledEmitted, answered = true, false, true
			bumpGeneration(st)
			st.LastEventAt = s.clock.Now().UnixMilli()
		}
		if answered {
			st.Listed++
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
	if !askedIncomplete {
		if err := writeAsked(); err != nil {
			return changed, err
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

func (s *Store) writeSibling(ctx context.Context, head contracts.CIHead, found State, fold func(*State) bool) (bool, error) {
	var otherHead error
	wrote, err := s.updateHeld(ctx, found.Owner, found.Repo, found.Number, found.SHA, "", func(st *State) bool {
		otherHead = namesHead(Key(found.Owner, found.Repo, found.Number, found.SHA), *st, head)
		return otherHead == nil && !st.Overflowed && fold(st)
	})
	return wrote, cmp.Or(err, otherHead)
}

func takeFacts(st *State, known State) bool {
	changed := false
	for id, facts := range known.SuiteFacts {
		held := st.SuiteFacts[id]
		merged := mergeFacts(held, facts)
		if sameFacts(merged, held) {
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
