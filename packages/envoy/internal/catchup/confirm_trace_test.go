package catchup_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// traceKind is what a seam of case (u)'s trace recorded.
type traceKind int

const (
	// traceCopy: the test stored a copy (identity, seq) at at, which the stream stored at stored,
	// with lines.
	traceCopy traceKind = iota
	// traceRead: the answer carrying copy seq reached replica at at, between reads of ENVOY_CONTROL's
	// identity that answered before and after.
	traceRead
	// traceRecord: replica's try that started at started published record at published, and the
	// stream acknowledged it at at, at stream sequence seq.
	traceRecord
	// traceRecordFailed: replica's publish of record was refused or went unanswered at at.
	traceRecordFailed
	// traceReadsFail and traceReadsResume: the replicas' reads of the pass subject fail at their read
	// seams from at, and answer again from at.
	traceReadsFail
	traceReadsResume
	// traceFull and traceRoom: ENVOY_CONTROL refuses stores from at, and has room again from at.
	traceFull
	traceRoom
	// traceRestore: an in-place restore of ENVOY_CONTROL gave it the identity identity at at.
	traceRestore
	// traceTryStart and traceTryDone: replica's try that started at started began, and returned, at
	// at (Hooks.ConfirmTry). traceTryDecided: that try prepared record, before its publish
	// (Hooks.HoldRecordPublish).
	traceTryStart
	traceTryDecided
	traceTryDone
	// traceTick: a moment of the test host's clock, at which (2)'s bounds are judged.
	traceTick
)

// traceEvent is one event of case (u)'s trace, at at on the test host's clock, which no step of a
// replica's wall clock moves.
type traceEvent struct {
	kind      traceKind
	at        time.Time
	replica   string
	identity  string
	before    string
	after     string
	seq       uint64
	stored    time.Time
	lines     []listenerwire.CatchupPassProject
	started   time.Time
	published time.Time
	record    listenerwire.CatchupVisibilityConfirmation
}

type traceCopyKey struct {
	identity string
	seq      uint64
}

type traceSpan struct{ start, end time.Time }

// within reports whether at lies in s, extended by after past its end.
func (s traceSpan) within(at time.Time, after time.Duration) bool {
	return !at.Before(s.start) && !at.After(s.end.Add(after))
}

// checkRecordTrace names each breach of case (u)'s invariants that events, in any order, hold under
// L l, M m and the writer's read slack, its read interval readEvery and its retry (10 s and 1 s in
// production, V85's 11 s and 1 s), ordered by when it shows, each once:
//
//   - (1) every record names a copy the test stored, by its sequence and the stored time it carries,
//     which its writer read under that identity, the identity read just before and just after the
//     read both naming it, at least L + M before the record's publish;
//   - (2) for each copy Y of the current identity, from L + M + readEvery + retry + the store time
//     after the test stored Y, the newest record names Y or a later copy of Y's identity, but for
//     (2)'s exceptions;
//   - (3) a replica stores at most one record naming each copy but after a refused or unanswered
//     publish of its own, or after a record below another's copy or naming another identity became
//     the newest, and where a copy names a project private with its fan-out applied revision at its
//     visibility revision r, the newest record names a copy that names it private at r or later with
//     an applied revision at r or later, by (2)'s bound.
//
// The store time is the covering record's own acked - started, so (2) holds where a try that started
// by L + M + readEvery + retry after Y stores a record naming Y or later. While a try that started by
// then has prepared no record, or one naming Y or later, it is in flight, and the copy is judged when
// it returns; a try held after preparing a lower record holds no other copy's bound.
func checkRecordTrace(events []traceEvent, l, m, readEvery, retry time.Duration) []string {
	events = slices.Clone(events)
	slices.SortStableFunc(events, func(a, b traceEvent) int { return a.at.Compare(b.at) })
	var breaches []string
	breach := func(format string, args ...any) { breaches = append(breaches, fmt.Sprintf(format, args...)) }

	type try struct {
		started time.Time
		decided *listenerwire.CatchupVisibilityConfirmation
	}
	var current string
	var restoredAt, graceAt time.Time
	copies := map[traceCopyKey]traceEvent{}
	var order []traceCopyKey
	reads := map[string]map[traceCopyKey]time.Time{}
	replicas := map[string]bool{}
	firstNewRead := map[string]time.Time{}
	stored := map[string]map[traceCopyKey]bool{}
	again := map[string]bool{}
	breached := map[traceCopyKey]bool{}
	inFlight := map[string]try{}
	var newest *traceEvent
	var failOpen, fullOpen *time.Time
	var failSpans, fullSpans []traceSpan

	// bound is the latest start of a try whose record meets (2) for key, false while it cannot
	// be judged yet: its copy stored while reads fail, a replica with no read under a restored
	// identity, or a bound inside a span ENVOY_CONTROL still refuses.
	bound := func(key traceCopyKey) (time.Time, bool) {
		base := copies[key].at
		if failOpen != nil && !base.Before(*failOpen) {
			return time.Time{}, false
		}
		for _, span := range failSpans {
			if span.within(base, 0) {
				base = span.end
			}
		}
		due := base.Add(l + m + readEvery + retry)
		if !restoredAt.IsZero() {
			for replica := range replicas {
				first, ok := firstNewRead[replica]
				if !ok {
					return time.Time{}, false
				}
				if next := first.Add(l + m + retry); next.After(due) {
					due = next
				}
			}
		}
		if !graceAt.IsZero() {
			if next := graceAt.Add(readEvery + retry); next.After(due) {
				due = next
			}
		}
		for _, span := range fullSpans {
			if span.within(due, 0) {
				due = span.end.Add(retry)
			}
		}
		if fullOpen != nil && !due.Before(*fullOpen) {
			return time.Time{}, false
		}
		return due, true
	}
	pending := func(key traceCopyKey, due time.Time) bool {
		for _, t := range inFlight {
			if t.started.After(due) {
				continue
			}
			if t.decided == nil || t.decided.StreamID == key.identity && t.decided.Confirmed >= key.seq {
				return true
			}
		}
		return false
	}
	judge := func(at time.Time) {
		if current == "" {
			return
		}
		for _, key := range order {
			if key.identity != current || breached[key] {
				continue
			}
			due, ok := bound(key)
			if !ok || !at.After(due) {
				continue
			}
			if newest == nil || newest.record.StreamID != key.identity || newest.record.Confirmed < key.seq {
				if pending(key, due) {
					continue
				}
				breached[key] = true
				named := "none"
				if newest != nil {
					named = fmt.Sprintf("%d of %s", newest.record.Confirmed, newest.record.StreamID)
				}
				breach("(2) bound: at %s no record names copy %d of %s or a later copy, and no try that began by its bound %s is in flight; the newest names %s", at.Format(time.RFC3339Nano), key.seq, key.identity, due.Format(time.RFC3339Nano), named)
				continue
			}
			named := copies[traceCopyKey{newest.record.StreamID, newest.record.Confirmed}]
			for _, line := range copies[key].lines {
				if line.Visibility != native.ProjectVisibilityPrivate || line.VisibilityRevision == nil || line.FanoutAppliedRevision == nil || *line.FanoutAppliedRevision < *line.VisibilityRevision {
					continue
				}
				r := *line.VisibilityRevision
				confirms := slices.ContainsFunc(named.lines, func(later listenerwire.CatchupPassProject) bool {
					return later.Project == line.Project && later.Visibility == native.ProjectVisibilityPrivate &&
						later.VisibilityRevision != nil && *later.VisibilityRevision >= r && later.FanoutAppliedRevision != nil && *later.FanoutAppliedRevision >= r
				})
				if !confirms {
					breached[key] = true
					breach("(3) switch: at %s the newest record names copy %d of %s, which confirms no closing of %s at revision %d that copy %d raised", at.Format(time.RFC3339Nano), newest.record.Confirmed, newest.record.StreamID, line.Project, r, key.seq)
				}
			}
		}
	}

	for i := range events {
		e := events[i]
		judge(e.at)
		switch e.kind {
		case traceCopy:
			key := traceCopyKey{e.identity, e.seq}
			copies[key] = e
			order = append(order, key)
			if current == "" {
				current = e.identity
			}
		case traceRead:
			replicas[e.replica] = true
			if e.before != e.after {
				continue
			}
			key := traceCopyKey{e.before, e.seq}
			if reads[e.replica] == nil {
				reads[e.replica] = map[traceCopyKey]time.Time{}
			}
			if _, ok := reads[e.replica][key]; !ok {
				reads[e.replica][key] = e.at
			}
			if !restoredAt.IsZero() && e.before == current {
				if _, ok := firstNewRead[e.replica]; !ok {
					firstNewRead[e.replica] = e.at
				}
			}
		case traceRecord:
			if t, ok := inFlight[e.replica]; ok && !t.started.Equal(e.started) {
				breach("(2) try: replica %s's record from a try started at %s, while its try in flight started at %s", e.replica, e.started.Format(time.RFC3339Nano), t.started.Format(time.RFC3339Nano))
			}
			key := traceCopyKey{e.record.StreamID, e.record.Confirmed}
			if copy, ok := copies[key]; !ok || !copy.stored.Equal(e.record.ConfirmedAt) {
				breach("(1) copy: replica %s's record names copy %d of %s stored at %s, which the test never stored", e.replica, key.seq, key.identity, e.record.ConfirmedAt.Format(time.RFC3339Nano))
			}
			if read, ok := reads[e.replica][key]; !ok {
				breach("(1) read: replica %s's record names copy %d of %s, which it never read between two reads of that identity", e.replica, key.seq, key.identity)
			} else if e.published.Before(read.Add(l + m)) {
				breach("(1) wait: replica %s published its record of copy %d of %s %s after its read, before L + M %s", e.replica, key.seq, key.identity, e.published.Sub(read), l+m)
			}
			if stored[e.replica] == nil {
				stored[e.replica] = map[traceCopyKey]bool{}
			}
			if stored[e.replica][key] && !again[e.replica] {
				breach("(3) twice: replica %s stored a second record of copy %d of %s at %s with no refused or unanswered publish or lower newest record between", e.replica, key.seq, key.identity, e.at.Format(time.RFC3339Nano))
			}
			stored[e.replica][key], again[e.replica] = true, false
			if newest == nil || e.seq > newest.seq {
				previous := newest
				newest = &events[i]
				if previous != nil && (e.record.StreamID != current || e.record.StreamID == previous.record.StreamID && e.record.Confirmed < previous.record.Confirmed) {
					graceAt = e.at
					for replica := range replicas {
						again[replica] = true
					}
				}
			}
		case traceRecordFailed:
			again[e.replica] = true
		case traceTryStart:
			if _, ok := inFlight[e.replica]; ok {
				breach("(2) try: replica %s began a try at %s while another was in flight", e.replica, e.started.Format(time.RFC3339Nano))
			}
			inFlight[e.replica] = try{started: e.started}
		case traceTryDecided:
			t, ok := inFlight[e.replica]
			if !ok {
				breach("(2) try: replica %s prepared a record with no try in flight", e.replica)
				continue
			}
			record := e.record
			t.decided = &record
			inFlight[e.replica] = t
		case traceTryDone:
			if t, ok := inFlight[e.replica]; !ok || !t.started.Equal(e.started) {
				breach("(2) try: replica %s ended a try started at %s that never began", e.replica, e.started.Format(time.RFC3339Nano))
			}
			delete(inFlight, e.replica)
			judge(e.at)
		case traceReadsFail:
			failOpen = &events[i].at
		case traceReadsResume:
			if failOpen != nil {
				failSpans = append(failSpans, traceSpan{*failOpen, e.at})
				failOpen = nil
			}
		case traceFull:
			fullOpen = &events[i].at
		case traceRoom:
			if fullOpen != nil {
				fullSpans = append(fullSpans, traceSpan{*fullOpen, e.at})
				fullOpen = nil
			}
		case traceRestore:
			current, restoredAt = e.identity, e.at
			clear(firstNewRead)
		}
	}
	return breaches
}

// recordTraceChecker checks case (u)'s trace as the seams record it (checkRecordTrace), failing the
// test at the first event that breaks (1) or (3), and, at its ticks each second, at the first moment
// (2)'s bound for a copy passes with no record naming it or a later copy. The check runs on a
// goroutine of its own, so a seam that records an event inside a replica's try never waits on it.
type recordTraceChecker struct {
	t                *testing.T
	l, m             time.Duration
	readEvery, retry time.Duration
	mu               sync.Mutex
	events           []traceEvent
	reported         map[string]bool
	changed          chan struct{}
}

func newRecordTraceChecker(t *testing.T, l, m, readEvery, retry time.Duration) *recordTraceChecker {
	c := &recordTraceChecker{t: t, l: l, m: m, readEvery: readEvery, retry: retry, reported: map[string]bool{}, changed: make(chan struct{}, 1)}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case at := <-ticker.C:
				c.add(traceEvent{kind: traceTick, at: at})
			case <-c.changed:
			}
			c.check()
		}
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
	return c
}

func (c *recordTraceChecker) add(e traceEvent) {
	c.mu.Lock()
	c.events = append(c.events, e)
	c.mu.Unlock()
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (c *recordTraceChecker) check() {
	breaches := checkRecordTrace(c.all(), c.l, c.m, c.readEvery, c.retry)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, breach := range breaches {
		if !c.reported[breach] {
			c.reported[breach] = true
			c.t.Errorf("case (u): %s", breach)
		}
	}
}

// breached reports whether the trace has broken an invariant, so the test stops at once.
func (c *recordTraceChecker) breached() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.reported) != 0
}

// all is every event so far, in the order the seams recorded them.
func (c *recordTraceChecker) all() []traceEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}

func TestTheTraceCheckerNamesEachBreach(t *testing.T) {
	t.Parallel()
	const l, m = 3 * time.Second, 2 * time.Second
	const readEvery, retry = 10 * time.Second, time.Second
	t0 := time.Unix(1_700_000_000, 0)
	at := func(seconds float64) time.Time { return t0.Add(time.Duration(seconds * float64(time.Second))) }
	revision := func(n uint64) *uint64 { return &n }
	stored := func(identity string, seq uint64, seconds float64, lines ...listenerwire.CatchupPassProject) traceEvent {
		return traceEvent{kind: traceCopy, identity: identity, seq: seq, at: at(seconds), stored: at(seconds), lines: lines}
	}
	read := func(replica, identity string, seq uint64, seconds float64) traceEvent {
		return traceEvent{kind: traceRead, replica: replica, before: identity, after: identity, seq: seq, at: at(seconds)}
	}
	record := func(replica, identity string, copy uint64, copyAt, published float64, seq uint64) traceEvent {
		return traceEvent{kind: traceRecord, replica: replica, started: at(published), published: at(published), at: at(published + 0.1), seq: seq,
			record: listenerwire.CatchupVisibilityConfirmation{StreamID: identity, Confirmed: copy, ConfirmedAt: at(copyAt)}}
	}
	event := func(kind traceKind, seconds float64) traceEvent { return traceEvent{kind: kind, at: at(seconds)} }
	private := func(visibility, applied uint64) listenerwire.CatchupPassProject {
		return listenerwire.CatchupPassProject{Project: "P", Visibility: native.ProjectVisibilityPrivate, VisibilityRevision: revision(visibility), FanoutAppliedRevision: revision(applied)}
	}
	try := func(kind traceKind, replica string, started, seconds float64) traceEvent {
		return traceEvent{kind: kind, replica: replica, started: at(started), at: at(seconds)}
	}
	decided := func(replica, identity string, copy uint64, seconds float64) traceEvent {
		return traceEvent{kind: traceTryDecided, replica: replica, at: at(seconds), record: listenerwire.CatchupVisibilityConfirmation{StreamID: identity, Confirmed: copy}}
	}
	slow := func(replica, identity string, copy uint64, copyAt, started, published float64, seq uint64) traceEvent {
		e := record(replica, identity, copy, copyAt, published, seq)
		e.started = at(started)
		return e
	}
	held := []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), stored("control", 8, 2), read("a", "control", 8, 3), try(traceTryStart, "a", 6, 6)}
	base := []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), record("a", "control", 7, 0, 6, 100)}
	with := func(events ...traceEvent) []traceEvent { return slices.Concat(base, events) }
	lower := []traceEvent{stored("control", 5, -5), read("b", "control", 5, -4), stored("control", 7, 0), read("a", "control", 7, 1),
		record("a", "control", 7, 0, 6, 100), record("b", "control", 5, -5, 20, 101)}
	for _, row := range []struct {
		name   string
		events []traceEvent
		want   string
	}{
		{"a trace that breaks nothing", with(event(traceTick, 20)), ""},
		{"a record of a copy the test never stored", with(record("a", "control", 8, 0, 7, 101)), "(1) copy"},
		{"a record whose stored time is not the copy's", with(record("a", "control", 7, 0.5, 7, 101)), "(1) copy"},
		{"a record of a copy its writer never read", []traceEvent{stored("control", 7, 0), read("b", "control", 7, 1), record("a", "control", 7, 0, 6, 100)}, "(1) read"},
		{"a record of a copy read across a change of identity before the read", []traceEvent{stored("control", 7, 0), {kind: traceRead, replica: "a", before: "old", after: "control", seq: 7, at: at(1)}, record("a", "control", 7, 0, 6, 100)}, "(1) read"},
		{"a record of a copy read across a change of identity after the read", []traceEvent{stored("control", 7, 0), {kind: traceRead, replica: "a", before: "control", after: "new", seq: 7, at: at(1)}, record("a", "control", 7, 0, 6, 100)}, "(1) read"},
		{"a record of another identity than its read", []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), record("a", "notifications", 7, 0, 6, 100)}, "(1) copy"},
		{"a record published before L + M from its read", []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), record("a", "control", 7, 0, 5.9, 100)}, "(1) wait"},
		{"a copy with no record past its bound", []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), event(traceTick, 16.5)}, "(2) bound"},
		{"a copy within its bound", []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), event(traceTick, 15.5)}, ""},
		{"a copy stored while reads fail, within the bound from the span's end", []traceEvent{event(traceReadsFail, -1), stored("control", 7, 0), event(traceReadsResume, 20), event(traceTick, 35.5)}, ""},
		{"a copy stored while reads fail, past the bound from the span's end", []traceEvent{event(traceReadsFail, -1), stored("control", 7, 0), event(traceReadsResume, 20), event(traceTick, 36.5)}, "(2) bound"},
		{"a copy while ENVOY_CONTROL refuses stores and within a second after room frees", []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), event(traceFull, 2), event(traceTick, 60), event(traceRoom, 60), event(traceTick, 60.9)}, ""},
		{"a copy past a second after room frees", []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), event(traceFull, 2), event(traceRoom, 60), event(traceTick, 61.1)}, "(2) bound"},
		{"a copy within L + M + 1 s after the replicas' first read under the new identity", []traceEvent{read("a", "control", 1, -10), {kind: traceRestore, identity: "restored", at: at(-1)}, stored("restored", 7, 0), read("a", "restored", 7, 20), event(traceTick, 25.9)}, ""},
		{"a copy past L + M + 1 s after the replicas' first read under the new identity", []traceEvent{read("a", "control", 1, -10), {kind: traceRestore, identity: "restored", at: at(-1)}, stored("restored", 7, 0), read("a", "restored", 7, 20), event(traceTick, 26.1)}, "(2) bound"},
		{"a lower record newest within 11 s", slices.Concat(lower, []traceEvent{event(traceTick, 31)}), ""},
		{"a lower record newest past 11 s", slices.Concat(lower, []traceEvent{event(traceTick, 31.3)}), "(2) bound"},
		{"a record stored again after a lower record became the newest", slices.Concat(lower, []traceEvent{record("a", "control", 7, 0, 25, 102), event(traceTick, 40)}), ""},
		{"a second record of one copy", with(record("a", "control", 7, 0, 7, 101)), "(3) twice"},
		{"a record stored again after a refused publish", with(traceEvent{kind: traceRecordFailed, replica: "a", at: at(6.5)}, record("a", "control", 7, 0, 7, 101)), ""},
		{"a record stored again by another replica", with(read("b", "control", 7, 1), record("b", "control", 7, 0, 7, 101)), ""},
		{"a closing confirmed by a later copy that still names it", []traceEvent{stored("control", 7, 0, private(10, 10)), stored("control", 8, 0.5, private(10, 10)), read("a", "control", 8, 1),
			record("a", "control", 8, 0.5, 6, 100), event(traceTick, 20)}, ""},
		{"a closing that the newest record's copy does not confirm", []traceEvent{stored("control", 7, 0, private(10, 10)), stored("control", 8, 0.5, private(10, 9)), read("a", "control", 8, 1),
			record("a", "control", 8, 0.5, 6, 100), event(traceTick, 20)}, "(3) switch"},
		{"a try begun by the bound whose record lands past it", []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), try(traceTryStart, "a", 15.5, 15.5), event(traceTick, 16.5),
			slow("a", "control", 7, 0, 15.5, 16.8, 100), try(traceTryDone, "a", 15.5, 17.6), event(traceTick, 20)}, ""},
		{"a try begun after the bound", []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), try(traceTryStart, "a", 16.5, 16.5),
			slow("a", "control", 7, 0, 16.5, 16.6, 100), try(traceTryDone, "a", 16.5, 16.8)}, "(2) bound"},
		{"a try begun by the bound that returns with no record", []traceEvent{stored("control", 7, 0), read("a", "control", 7, 1), try(traceTryStart, "a", 15, 15), try(traceTryDone, "a", 15, 18)}, "(2) bound"},
		{"a held try that prepared a lower record holds no later copy's bound", slices.Concat(held, []traceEvent{decided("a", "control", 7, 6.1), event(traceTick, 18.5)}), "(2) bound"},
		{"a held try that has prepared nothing holds the bound while in flight", slices.Concat(held, []traceEvent{event(traceTick, 18.5)}), ""},
		{"a try that ends with no start", with(try(traceTryDone, "a", 7, 7.5)), "(2) try"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := checkRecordTrace(row.events, l, m, readEvery, retry)
			if row.want == "" && len(got) != 0 {
				t.Fatalf("the checker names %q, want no breach", got)
			}
			if row.want != "" && !slices.ContainsFunc(got, func(b string) bool { return strings.HasPrefix(b, row.want) }) {
				t.Fatalf("the checker names %q, want a breach of %s", got, row.want)
			}
		})
	}
	shuffled := with(event(traceTick, 20))
	slices.Reverse(shuffled)
	if got := checkRecordTrace(shuffled, l, m, readEvery, retry); len(got) != 0 {
		t.Fatalf("the checker names %q for events recorded out of order, want no breach", got)
	}
}
