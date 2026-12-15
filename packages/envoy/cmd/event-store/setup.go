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
	chosen, fold, err := w.chooseMark(ctx, info, d)
	if err != nil {
		return err
	}

	start := seenState{seq: info.floor(), created: info.created}
	var seen seenState
	switch {
	case chosen != nil:
		start = seenState{seq: chosen.through, key: chosen.throughKey, created: chosen.created}
		// The stream restored over what was seen: the chosen mark, every mark of this key newer
		// than it, and the seen held in memory.
		top := seenState{seq: chosen.seen, key: chosen.seenKey, created: chosen.created}
		newer, err := w.highestSeenAfter(ctx, key, chosen.at)
		if err != nil {
			return err
		}
		if newer != nil && newer.seen > top.seq {
			top = seenState{seq: newer.seen, key: newer.seenKey, created: newer.created}
		}
		if held := w.seen[key]; held.seq > top.seq {
			top = held
		}
		if seen, err = w.restoredOverSeen(ctx, key, start.seq, start, top, info, d, captured); err != nil {
			return err
		}
	case !fold.any:
		if start.key, err = w.stream.keyAt(ctx, start.seq); err != nil {
			return err
		}
		if info.first > 1 {
			w.holdGap(heldGap{stream: key, first: 1, last: info.first - 1, base: reasonBeforeStore, ending: endingFor(reasonBeforeStore, captured)})
		}
		if seen, err = w.restoredOverSeen(ctx, key, start.seq, start, w.seenFrom(key, seenState{}), info, d, captured); err != nil {
			return err
		}
	default:
		if start.key, err = w.stream.keyAt(ctx, start.seq); err != nil {
			return err
		}
		reason := reasonFiltersChanged
		if fold.ownFilters {
			reason = reasonExpired
		}
		if info.first > 1 {
			w.holdGap(heldGap{stream: key, first: 1, last: info.first - 1, base: reason, ending: endingFor(reason, captured)})
		}
		t := fold.t
		if !fold.present {
			t = info.floor()
		}
		if seen, err = w.restoredOverSeen(ctx, key, t, start, w.seenFrom(key, fold.seen), info, d, captured); err != nil {
			return err
		}
	}
	if err := w.otherKeys(ctx, key); err != nil {
		return err
	}

	w.locked(func() {
		if w.current != key {
			w.fallbackFrom, w.fallbackThrough, w.ownMarkAt = 0, 0, time.Time{}
		}
		w.current, w.p, w.pKey, w.created = key, start.seq, start.key, start.created
		w.seen[key] = seen
		w.newest = nil
		if chosen != nil {
			newest := chosen.clone()
			w.newest = &newest
		}
	})
	w.narrow(key, captured)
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
	stopped := false
	w.locked(func() {
		if w.tail.fromSetup && info.last-min(info.last, w.p) <= fetchBatch {
			w.tail.running, stopped = false, true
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
	if stopped {
		slog.Info("setup stops the tail it started: p is within a batch of the stream's last sequence", "key", key, "p", start.seq, "last", info.last)
	}
	return nil
}

// seenFrom is "the seen setup works from" for key: the higher of marks, the highest seen of its
// marks with that row's anchor and created time, and the seen the writer holds in memory for it.
func (w *writer) seenFrom(key string, marks seenState) seenState {
	if held := w.seen[key]; held.seq >= marks.seq {
		return held
	}
	return marks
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
// and the one held, unless the row is already there. When s is held in memory alone, a mark of
// that key records it, so the gap survives a restart before it lands.
func (w *writer) otherKeys(ctx context.Context, key string) error {
	keys, err := w.readKeys(ctx)
	if err != nil {
		return err
	}
	others, marked := map[string]uint64{}, map[string]uint64{}
	for _, k := range keys {
		if k.key != key {
			others[k.key], marked[k.key] = k.seen, k.seen
		}
	}
	for other, held := range w.seen {
		if other != key && keyStream(other) == w.stream.name {
			others[other] = max(others[other], held.seq)
		}
	}
	for _, other := range slices.Sorted(maps.Keys(others)) {
		s := others[other]
		if s == 0 {
			continue
		}
		t, err := w.presentThrough(ctx, other)
		if err != nil {
			return err
		}
		if s <= t {
			continue
		}
		g := heldGap{stream: other, first: t + 1, last: s, base: reasonRecreated, ending: countUnknown}
		there, err := w.newCanaryLookups().all(ctx, []string{gapCanary(g.row())})
		if err != nil {
			return err
		}
		if there {
			continue
		}
		w.holdGap(g)
		if s > marked[other] {
			if err := w.markHeldSeen(ctx, other, w.seen[other]); err != nil {
				return err
			}
		}
	}
	return nil
}
