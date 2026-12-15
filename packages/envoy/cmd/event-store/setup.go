package main

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"
)

// setup is rule 5, at start and after any error: the replica check, the start position p from
// the highest valid mark of the key NATS carries now, the gaps the marks and the seen the writer
// holds call for, and the start mark. A running tail goes on through it; one starts at the
// stream's last sequence when none runs, so it stores while setup searches the marks.
func (w *writer) setup(ctx context.Context) error {
	w.locked(func() { w.ready = false })
	quorum, err := w.readQuorum(ctx)
	if err != nil {
		return err
	}
	info, err := w.stream.info(ctx)
	if err != nil {
		return err
	}
	key, captured := info.key, w.cover(info)
	d := &deletes{w: w}
	if err := w.setupTail(ctx, info, d); err != nil {
		return err
	}
	marks, err := w.readMarks(ctx)
	if err != nil {
		return err
	}
	lookups := w.newCanaryLookups()
	chosen, err := w.chooseMark(ctx, info, marks, lookups, d)
	if err != nil {
		return err
	}

	var mine []mark
	for _, m := range marks {
		if m.stream == key {
			mine = append(mine, m)
		}
	}
	start := seenState{seq: info.floor(), created: info.created}
	var seen seenState
	switch {
	case chosen != nil:
		start = seenState{seq: chosen.through, key: chosen.throughKey, created: chosen.created}
		// The stream restored over what was seen: the chosen mark, every mark of this key newer
		// than it, and the seen held in memory.
		top := seenState{seq: chosen.seen, key: chosen.seenKey, created: chosen.created}
		for _, m := range mine {
			if m.at.After(chosen.at) && m.seen > top.seq {
				top = seenState{seq: m.seen, key: m.seenKey, created: m.created}
			}
		}
		if held := w.seen[key]; held.seq > top.seq {
			top = held
		}
		seen, err = w.restoredOverSeen(ctx, key, start.seq, start, top, info, d, captured)
	case len(mine) == 0:
		if start.key, err = w.stream.keyAt(ctx, start.seq); err != nil {
			return err
		}
		if info.first > 1 {
			w.holdGap(heldGap{stream: key, first: 1, last: info.first - 1, base: reasonBeforeStore, ending: endingFor(reasonBeforeStore, captured)})
		}
		seen, err = w.restoredOverSeen(ctx, key, start.seq, start, w.seenFrom(key, nil), info, d, captured)
	default:
		if start.key, err = w.stream.keyAt(ctx, start.seq); err != nil {
			return err
		}
		reason := reasonFiltersChanged
		if slices.ContainsFunc(mine, func(m mark) bool { return m.filters == w.filterList }) {
			reason = reasonExpired
		}
		if info.first > 1 {
			w.holdGap(heldGap{stream: key, first: 1, last: info.first - 1, base: reason, ending: endingFor(reason, captured)})
		}
		t, present, err := highestPresent(ctx, key, marks, lookups)
		if err != nil {
			return err
		}
		if !present {
			t = info.floor()
		}
		seen, err = w.restoredOverSeen(ctx, key, t, start, w.seenFrom(key, marks), info, d, captured)
	}
	if err != nil {
		return err
	}
	if err := w.otherKeys(ctx, key, marks, lookups); err != nil {
		return err
	}

	w.locked(func() {
		if w.current != key {
			w.storedAbove, w.ownMarkAt = 0, time.Time{}
		}
		w.current, w.p, w.pKey, w.created = key, start.seq, start.key, start.created
		w.seen[key] = seen
		w.newest = nil
		if chosen != nil {
			newest := chosen.clone()
			w.newest = &newest
		}
	})
	w.flushGaps(ctx, loopSetup, quorum)
	if quorum > 0 && !w.holdsGapsOf(key) {
		m := mark{stream: key, filters: w.filterList, through: start.seq, throughKey: start.key, created: start.created, seen: seen.seq, seenKey: seen.key, prevCanaries: w.prevCanaries()}
		if chosen != nil {
			m.canaries = union(chosen.canaries, w.claimed)
		} else {
			m.canaries = union(w.claimed)
		}
		if m, err := w.appendMark(ctx, loopSetup, m, quorum); err != nil {
			slog.Warn("the start mark missed its quorum; going on with p in memory", "error", err)
		} else {
			w.locked(func() { w.newest, w.claimed, w.ownMarkAt = &m, nil, m.at })
		}
	}
	w.locked(func() {
		if w.tail.fromSetup && info.last-min(info.last, w.p) <= fetchBatch {
			w.tail.running = false
		}
		w.tail.fromSetup = false
		if w.reread != nil && w.reread.key != key {
			w.reread = nil
		}
		if w.reread != nil {
			w.reread.lo = w.p
			if w.reread.lo >= w.reread.hi {
				w.reread = nil
			}
		}
		w.ready = true
	})
	return nil
}

// seenFrom is "the seen setup works from" for key: the highest of its marks' seen and the seen
// the writer holds in memory for it, with that row's anchor and created time.
func (w *writer) seenFrom(key string, marks []mark) seenState {
	s := w.seen[key]
	for _, m := range marks {
		if m.stream == key && m.seen > s.seq {
			s = seenState{seq: m.seen, key: m.seenKey, created: m.created}
		}
	}
	return s
}

// restoredOverSeen writes the gap (from, s] "stream restored" when s is above from, is at or
// above the stream's first sequence, and the stream no longer holds the message s's anchor names
// and did not delete it under s's own created time. It returns the seen setup then holds: p with
// p's anchor after that gap, s otherwise.
func (w *writer) restoredOverSeen(ctx context.Context, key string, from uint64, p, s seenState, info streamInfo, d *deletes, captured capture) (seenState, error) {
	if s.seq > from && s.seq >= max(info.first, 1) {
		holds, deleted, err := w.anchorHolds(ctx, s.seq, s.key, s.created, info, d)
		if err != nil {
			return seenState{}, err
		}
		if !holds {
			w.holdGap(heldGap{stream: key, first: from + 1, last: s.seq, base: reasonRestored, ending: endingFor(reasonRestored, captured)})
			return p, nil
		}
		if deleted {
			s.key = ""
		}
	}
	if s.seq < p.seq {
		return p, nil
	}
	return s, nil
}

// otherKeys is setup's "Another key": for every other key of the stream name that a mark names or
// that the writer holds a seen for, the gap (t, s] "stream recreated" under that key, t being the
// highest through of its marks whose canaries are present and s the highest seen of its marks
// and the one held, unless the row is already there.
func (w *writer) otherKeys(ctx context.Context, key string, marks []mark, lookups *canaryLookups) error {
	others := map[string]bool{}
	for _, m := range marks {
		if m.stream != key {
			others[m.stream] = true
		}
	}
	for other := range w.seen {
		if other != key && keyStream(other) == w.stream.name {
			others[other] = true
		}
	}
	for _, other := range slices.Sorted(maps.Keys(others)) {
		t, _, err := highestPresent(ctx, other, marks, lookups)
		if err != nil {
			return err
		}
		s := w.seenFrom(other, marks).seq
		if s <= t {
			continue
		}
		g := heldGap{stream: other, first: t + 1, last: s, base: reasonRecreated, ending: countUnknown}
		there, err := lookups.all(ctx, []string{gapCanary(g.row())})
		if err != nil {
			return err
		}
		if !there {
			w.holdGap(g)
		}
	}
	return nil
}
