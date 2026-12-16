package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"
)

var (
	// errNewStream sends the writer back to setup: the stream carries a new id.
	errNewStream = errors.New("the stream carries a new id: it was recreated")
	// errStreamRestored sends the writer back to setup: the stream was restored under its id.
	errStreamRestored = errors.New("the stream was restored under its id")
)

// Gap reasons, before the ending that says what the range says about the count.
const (
	reasonExpired         = "expired before covered"
	reasonExpiredNoQuorum = "expired while quorum failed; rows may be stored"
	reasonRestored        = "stream restored"
	reasonRecreated       = "stream recreated"
	reasonDeleted         = "deleted before read"
	reasonBeforeStore     = "before the store began"
	reasonFiltersChanged  = "capture filters changed"
	endingCountExact      = "; count exact"
	endingCountUnknown    = "; count unknown"
)

// gapEnding is what a gap row's reason says about the count of its range.
type gapEnding int

const (
	countUnknown gapEnding = iota
	countExact
	// noCount is the ending of "expired while quorum failed; rows may be stored", which says
	// neither.
	noCount
)

// capture is what every stream info read of a round, or of a setup, showed: whether the stream
// carried only subjects within the capture filters.
type capture int

const (
	partlyCaptured capture = iota
	fullyCaptured
)

// cover is the capture info shows.
func (w *writer) cover(info streamInfo) capture {
	if coveredBy(info.subjects, w.filters) {
		return fullyCaptured
	}
	return partlyCaptured
}

// endingFor is the ending of a gap with reason base, found under c. A range can be exact only
// when every sequence in it was a captured message; a recreated key's configuration can no
// longer be read, and a filter change makes the range's own filters differ from today's.
func endingFor(base string, c capture) gapEnding {
	switch {
	case base == reasonExpiredNoQuorum:
		return noCount
	case base == reasonRecreated || base == reasonFiltersChanged || c != fullyCaptured:
		return countUnknown
	}
	return countExact
}

// gapRow is one row of events.gaps, by the table's sorting key.
type gapRow struct {
	stream      string
	first, last uint64
	reason      string
}

// heldGap is a gap found and not yet inserted with quorum. Its ending stays open until then: an
// info that shows a subject outside the filters turns an exact one to unknown in place.
type heldGap struct {
	stream      string
	first, last uint64
	base        string
	ending      gapEnding
}

func (g heldGap) row() gapRow {
	reason := g.base
	switch g.ending {
	case countExact:
		reason += endingCountExact
	case countUnknown:
		reason += endingCountUnknown
	}
	return gapRow{stream: g.stream, first: g.first, last: g.last, reason: reason}
}

// holdGap holds g until it is inserted with quorum. The writer holds one gap per (key, first
// sequence, reason) and raises its last sequence, so an expiry found again while p cannot pass it
// is one row once quorum holds.
func (w *writer) holdGap(g heldGap) {
	w.locked(func() {
		for i := range w.gaps {
			held := &w.gaps[i]
			if held.stream == g.stream && held.first == g.first && held.base == g.base {
				held.last = max(held.last, g.last)
				if g.ending == countUnknown {
					held.ending = countUnknown
				}
				return
			}
		}
		w.gaps = append(w.gaps, g)
	})
}

// narrow turns every exact gap held for key to "count unknown" when c shows a subject outside
// the filters.
func (w *writer) narrow(key string, c capture) {
	if c == fullyCaptured {
		return
	}
	w.locked(func() {
		for i := range w.gaps {
			if w.gaps[i].stream == key && w.gaps[i].ending == countExact {
				w.gaps[i].ending = countUnknown
			}
		}
	})
}

// holdsGapsOf reports whether a gap of key waits for quorum.
func (w *writer) holdsGapsOf(key string) bool {
	return slices.ContainsFunc(w.gaps, func(g heldGap) bool { return g.stream == key })
}

// holdsRestoreGapOf reports whether a "stream restored" gap of key waits for quorum.
func (w *writer) holdsRestoreGapOf(key string) bool {
	return slices.ContainsFunc(w.gaps, func(g heldGap) bool { return g.stream == key && g.base == reasonRestored })
}

// expiryGap is the gap [p + 1, last] of an expiry in key (steps 2.4 and 2.6). When rule 7's
// fallback stored rows inside that range while their quorum failed, rows no mark claims, its reason
// says the range may hold stored rows, so the gap alert can tell a precision cost from a loss.
// Rows the tail stored with quorum above the range leave the reason a loss.
func (w *writer) expiryGap(key string, last uint64, captured capture) heldGap {
	w.mu.Lock()
	defer w.mu.Unlock()
	base := reasonExpired
	if w.fallbackThrough > w.p && max(w.fallbackFrom, w.p+1) <= last {
		base = reasonExpiredNoQuorum
	}
	return heldGap{stream: key, first: w.p + 1, last: last, base: base, ending: endingFor(base, captured)}
}

// flushGaps inserts every held gap with quorum, which claims each for the next mark; when the
// quorum fails, or quorum is 0 for an unread replica check, it inserts them under rule 7 and keeps
// them held. It reports whether they landed with quorum.
func (w *writer) flushGaps(ctx context.Context, loop loopName, quorum int) bool {
	if len(w.gaps) == 0 {
		return true
	}
	rows := make([]gapRow, len(w.gaps))
	for i, g := range w.gaps {
		rows[i] = g.row()
	}
	body, err := gapsBody(rows)
	if err != nil {
		slog.Error("event store gap rows", "error", err)
		return false
	}
	if quorum > 0 {
		w.hooks.onInsert(ctx, insertPoint{loop: loop, table: "gaps", rows: len(rows), quorum: quorum})
		err := w.ch.insertQuorum(ctx, "gaps", body, quorum)
		if err == nil {
			w.locked(func() {
				for _, row := range rows {
					w.claimed = append(w.claimed, gapCanary(row))
				}
				w.gaps = nil
			})
			return true
		}
		slog.Warn("gap rows missed their quorum; inserting them on every address", "error", err)
	}
	w.hooks.onInsert(ctx, insertPoint{loop: loop, table: "gaps", rows: len(rows)})
	if _, err := w.ch.insertEach(ctx, "gaps", body); err != nil {
		slog.Warn("gap rows reached no address", "error", err)
	}
	return false
}

// insertBatch inserts rows into events.bus with quorum; when the quorum fails, or quorum is 0 for
// an unread replica check, it sends the same rows to every address that answers (rule 7). landed
// reports the quorum; stored that some address took the rows.
func (w *writer) insertBatch(ctx context.Context, loop loopName, rows []busRow, quorum int, body *[]byte) (landed, stored bool) {
	*body = busBody((*body)[:0], rows)
	if quorum > 0 {
		w.hooks.onInsert(ctx, insertPoint{loop: loop, table: "bus", rows: len(rows), quorum: quorum})
		err := w.ch.insertQuorum(ctx, "bus", *body, quorum)
		if err == nil {
			return true, true
		}
		slog.Warn("a batch missed its quorum; inserting it on every address", "loop", loop, "rows", len(rows), "error", err)
	}
	w.hooks.onInsert(ctx, insertPoint{loop: loop, table: "bus", rows: len(rows)})
	n, err := w.ch.insertEach(ctx, "bus", *body)
	if err != nil {
		slog.Warn("a batch reached no address", "loop", loop, "rows", len(rows), "error", err)
	}
	return false, n > 0
}

// noteFallback records the sequences from through through of current, stored above p by rule 7's
// fallback while their quorum failed, which no mark claims. The range is kept as one span, so it
// may name sequences no row was stored at; a reason that says "rows may be stored" stays true.
func (w *writer) noteFallback(key string, from, through uint64) {
	w.locked(func() {
		if key != w.current {
			return
		}
		if w.fallbackThrough <= w.p {
			w.fallbackFrom, w.fallbackThrough = from, through
			return
		}
		w.fallbackFrom, w.fallbackThrough = min(w.fallbackFrom, from), max(w.fallbackThrough, through)
	})
}

// readQuorum is rule 1's replica check on one answering address: the insert_quorum it gives, or 0
// when no address answered it, which counts as a quorum failure. Its error is a stop.
func (w *writer) readQuorum(ctx context.Context) (int, error) {
	read, err := w.ch.readReplicas(ctx)
	if errors.As(err, new(stopError)) {
		return 0, err
	}
	if err != nil {
		slog.Warn("no replica read; storing under rule 7 with no mark", "error", err)
		return 0, nil
	}
	if err := w.ch.checkMembership(read); err != nil {
		return 0, err
	}
	return w.ch.quorum(read), nil
}

// checkStore is step 2.2's canary check: every key the newest mark's canaries and prev_canaries
// name must still be in its table. Both lists, because a restore between a round's check and its
// mark lets that mark's canaries name rows inserted after the restore.
func (w *writer) checkStore(ctx context.Context) error {
	if w.newest == nil {
		return nil
	}
	present, err := w.newCanaryLookups().all(ctx, w.newest.canaries, w.newest.prevCanaries)
	if err != nil {
		return err
	}
	if !present {
		return errStoreRestored
	}
	return nil
}

// markKind names the mark a round appended.
type markKind string

const (
	noMark       markKind = ""
	roundMark    markKind = "round"
	noInsertMark markKind = "no insert lands"
)

// roundOutcome is what one round of p did.
type roundOutcome struct {
	// read is the number of captured messages the batch held, and through its b.
	read    int
	through uint64
	// more: the batch ended at its size before the stream's last sequence.
	more bool
	// failed: a get failed and ended the batch.
	failed bool
	mark   markKind
	// missed: the replica read, an insert or the mark did not reach quorum.
	missed bool
}

// round runs one round of p for the key NATS carries now (rule 2), steps 1 to 7. An error sends
// the writer back to setup; errStreamRestored, errNewStream and errStoreRestored name why.
func (w *writer) round(ctx context.Context) (roundOutcome, error) {
	var out roundOutcome
	if !w.ready {
		return out, errors.New("a round before setup")
	}
	key := w.current

	// 1. Info, and the message at L.
	info, err := w.stream.info(ctx)
	if err != nil {
		return out, err
	}
	if info.key != key {
		return out, errNewStream
	}
	captured := w.cover(info)
	lastKey, err := w.stream.keyAt(ctx, info.last)
	if err != nil {
		return out, err
	}
	if info.last-min(info.last, w.p) > fetchBatch {
		w.startTail(tailState{key: key, q: info.last, qKey: lastKey, created: info.created})
	}

	// 2. Store check: the canaries, then the replica read.
	if err := w.checkStore(ctx); err != nil {
		return out, err
	}
	quorum, err := w.readQuorum(ctx)
	if err != nil {
		return out, err
	}
	out.missed = quorum == 0

	// 3. Stream check.
	seen := w.seen[key]
	restored, err := w.checkStream(ctx, info, &seen)
	if err != nil {
		return out, err
	}
	if restored {
		if seen.seq > w.p {
			w.holdGap(heldGap{stream: key, first: w.p + 1, last: seen.seq, base: reasonRestored, ending: endingFor(reasonRestored, captured)})
		}
		w.flushGaps(ctx, loopRound, quorum)
		return out, errStreamRestored
	}
	raised := info.last != seen.seq
	w.locked(func() {
		w.seen[key] = seenState{seq: info.last, key: lastKey, created: info.created}
		w.created = info.created
	})
	w.narrow(key, captured)

	// 4. Expiry. p never passes a gap row that is not inserted with quorum.
	if info.first > w.p+1 {
		w.holdGap(w.expiryGap(key, info.first-1, captured))
	}
	if w.flushGaps(ctx, loopRound, quorum) && info.first > w.p+1 {
		w.locked(func() { w.p, w.pKey = info.first-1, "" })
	}

	// 5. Read, and insert as one insert.
	from, fromKey := w.p, w.pKey
	read := w.readBatch(ctx, loopRound, w.roundRows, from, info.last)
	w.roundRows = read.rows
	if read.failed != nil {
		slog.Warn("a get failed; the round's batch ends before it", "error", read.failed)
	}
	bKey := read.throughKey(from, fromKey, info.last, lastKey)
	out.read, out.through = len(read.rows), read.through
	out.more, out.failed = !read.exhausted && read.failed == nil, read.failed != nil
	landed := true
	if len(read.rows) > 0 {
		w.flushGaps(ctx, loopRound, quorum)
		var stored bool
		landed, stored = w.insertBatch(ctx, loopRound, read.rows, quorum, &w.roundBody)
		if !landed {
			out.missed = true
			w.startTail(tailState{key: key, q: read.through, qKey: bKey, created: info.created})
			w.rereadBelowTail(key, read.through)
			if stored {
				w.noteFallback(key, read.rows[0].seq, read.through)
			}
		}
	}

	// 6. Second info, the message at b and at seen.
	again, err := w.stream.info(ctx)
	if err != nil {
		return out, err
	}
	if again.key != key {
		return out, errNewStream
	}
	captured = min(captured, w.cover(again))
	w.narrow(key, captured)
	if again.first > w.p+1 {
		w.holdGap(w.expiryGap(key, again.first-1, captured))
	}
	d := &deletes{w: w}
	if again.span() != again.msgs {
		if err := w.holdDeleted(ctx, d, read, captured); err != nil {
			return out, err
		}
	}
	w.flushGaps(ctx, loopRound, quorum)
	seen = w.seen[key]
	if again.last < read.through || !again.created.Equal(w.created) {
		return out, errStreamRestored
	}
	// The round can hold two readings of the message at b: the get that took it and, when b is
	// seen, step 2.1's read at L. Each must still be the message there.
	heldAtB := bKey
	holds, deleted, err := w.anchorHolds(ctx, read.through, bKey, w.created, again, d)
	if err != nil {
		return out, err
	}
	if !holds {
		return out, errStreamRestored
	}
	if deleted {
		bKey = ""
	}
	if seen.seq != read.through || seen.key != heldAtB {
		holds, deleted, err := w.anchorHolds(ctx, seen.seq, seen.key, seen.created, again, d)
		if err != nil {
			return out, err
		}
		if !holds {
			return out, errStreamRestored
		}
		if deleted {
			seen.key = ""
		}
	} else {
		seen.key = bKey
	}
	w.locked(func() { w.seen[key] = seen })

	// 7. Mark.
	idle := len(read.rows) == 0 && len(w.claimed) == 0 && !raised && read.through == w.p
	due := w.newest == nil || time.Since(w.newest.at) >= w.timing.idleMark
	if quorum > 0 && landed && !w.holdsGapsOf(key) {
		if idle && !due {
			return out, nil
		}
		m := mark{stream: key, filters: w.filterList, through: read.through, throughKey: bKey, created: info.created, seen: seen.seq, seenKey: seen.key, canaries: w.roundCanaries(read.rows), prevCanaries: w.prevCanaries()}
		m, err := w.appendMark(ctx, loopRound, m, quorum)
		if err != nil {
			slog.Warn("a round's mark missed its quorum", "error", err)
			out.missed = true
			return out, nil
		}
		w.locked(func() {
			w.newest, w.claimed, w.ownMarkAt = &m, nil, m.at
			w.p, w.pKey = read.through, bKey
		})
		out.mark = roundMark
		return out, nil
	}
	out.missed = true
	// Not while a "stream restored" gap of the key is held: setup holds it with seen lowered to p,
	// found from a higher seen of an older mark, and a mark now would be the newest at its through
	// and hide that seen from a restart, which would then never write the gap. Another held gap
	// leaves the stream's sequences in place, so a restart finds it again.
	if quorum > 0 && w.newest != nil && !w.holdsRestoreGapOf(key) && (seen.seq > w.newest.seen || len(w.claimed) > 0 || due) {
		if w.noInsertMark(ctx, quorum) {
			out.mark = noInsertMark
		}
	}
	return out, nil
}

// checkStream is step 2.3: the messages at p and at seen must still be the ones held, and L not
// below either. A message absent where one was held, and deleted and not replaced, leaves an empty
// anchor; any other difference is a restore of the stream under its id. seen's anchor is updated in
// place.
func (w *writer) checkStream(ctx context.Context, info streamInfo, seen *seenState) (bool, error) {
	if info.last < w.p || info.last < seen.seq {
		return true, nil
	}
	d := &deletes{w: w}
	holds, deleted, err := w.anchorHolds(ctx, w.p, w.pKey, w.created, info, d)
	if err != nil || !holds {
		return !holds, err
	}
	if deleted {
		w.locked(func() { w.pKey = "" })
	}
	holds, deleted, err = w.anchorHolds(ctx, seen.seq, seen.key, seen.created, info, d)
	if err != nil || !holds {
		return !holds, err
	}
	if deleted {
		seen.key = ""
	}
	return false, nil
}

// holdDeleted holds a gap "deleted before read" over each run of sequences in (p, b] that the
// deleted details name and the read did not return.
func (w *writer) holdDeleted(ctx context.Context, d *deletes, read batch, captured capture) error {
	details, err := d.read(ctx)
	if err != nil {
		return err
	}
	captured = min(captured, w.cover(details))
	var runs [][2]uint64
	for _, seq := range slices.Sorted(maps.Keys(details.deleted)) {
		if seq <= w.p || seq > read.through || read.holds(seq) {
			continue
		}
		if n := len(runs); n > 0 && runs[n-1][1]+1 == seq {
			runs[n-1][1] = seq
		} else {
			runs = append(runs, [2]uint64{seq, seq})
		}
	}
	for _, run := range runs {
		w.holdGap(heldGap{stream: w.current, first: run[0], last: run[1], base: reasonDeleted, ending: endingFor(reasonDeleted, captured)})
	}
	return nil
}

// roundCanaries are the canaries of a round's mark: the message keys of the first and last row
// of its batch, or the bus keys of the mark before it when it inserted no captured row; and every
// gap row claimed since the mark before it, or that mark's gap keys when none was.
func (w *writer) roundCanaries(rows []busRow) []string {
	var busKeys, gapKeys []string
	if w.newest != nil {
		busKeys, gapKeys = splitCanaries(w.newest.canaries)
	}
	if len(rows) > 0 {
		busKeys = []string{rows[0].key, rows[len(rows)-1].key}
	}
	if len(w.claimed) > 0 {
		gapKeys = w.claimed
	}
	return union(busKeys, gapKeys)
}

// prevCanaries are the canaries of the mark the next one continues.
func (w *writer) prevCanaries() []string {
	if w.newest == nil {
		return []string{}
	}
	return slices.Clone(w.newest.canaries)
}

// noInsertMark is "When no insert lands": a mark at the newest mark's through, with its
// through_key, created and canaries plus every gap row inserted since it, recording the raised
// seen so a restart still knows what the writer saw. It reports whether the mark landed.
func (w *writer) noInsertMark(ctx context.Context, quorum int) bool {
	seen := w.seen[w.current]
	m := mark{stream: w.current, filters: w.filterList, through: w.newest.through, throughKey: w.newest.throughKey, created: w.newest.created, seen: max(seen.seq, w.newest.seen), seenKey: seen.key, canaries: union(w.newest.canaries, w.claimed), prevCanaries: w.prevCanaries()}
	if w.newest.seen > seen.seq {
		m.seenKey = w.newest.seenKey
	}
	m, err := w.appendMark(ctx, loopRound, m, quorum)
	if err != nil {
		slog.Warn("no mark landed; the writer holds what it saw in memory", "error", err)
		return false
	}
	w.locked(func() { w.newest, w.claimed, w.ownMarkAt = &m, nil, m.at })
	return true
}

// refresh appends anew, with quorum, the newest mark of each key of the stream name that NATS no
// longer carries, whichever process wrote it, so its newest mark never ages past the marks' TTL
// while the key NATS carries now appends marks. The copy keeps that mark's through, anchor,
// created, filters and canaries, takes them as its prev_canaries, and records the higher of its
// seen and the one the writer holds for that key. It runs only while this process appended a mark
// of the current key within refreshWindow; it reports whether it ran, and a refresh that did not
// is due again at the next round.
func (w *writer) refresh(ctx context.Context) (bool, error) {
	if w.ownMarkAt.IsZero() || time.Since(w.ownMarkAt) >= w.timing.refreshWindow {
		return false, nil
	}
	quorum, err := w.readQuorum(ctx)
	if err != nil || quorum == 0 {
		return false, err
	}
	keys, err := w.readKeys(ctx)
	if err != nil {
		return false, err
	}
	var fresh []mark
	for _, k := range keys {
		if k.key == w.current {
			continue
		}
		newest, err := w.newestMark(ctx, k.key)
		if err != nil {
			return false, err
		}
		if newest == nil {
			continue
		}
		m := newest.clone()
		m.prevCanaries = slices.Clone(m.canaries)
		if held := w.seen[k.key]; held.seq > m.seen {
			m.seen, m.seenKey = held.seq, held.key
		}
		fresh = append(fresh, m)
	}
	if len(fresh) > 0 {
		if err := w.appendMarks(ctx, loopRefresh, fresh, quorum); err != nil {
			return false, fmt.Errorf("refresh the marks of keys the stream no longer carries: %w", err)
		}
	}
	w.locked(func() { w.refreshAt = time.Now().Add(w.timing.refreshEvery) })
	return true, nil
}

// markHeldSeen appends, with quorum, a mark of a key the stream no longer carries that records the
// seen the writer holds for it in memory and no mark records: the key's newest mark with that seen,
// or, for a key no mark names, a mark through 0. Without it a restart before that key's "stream
// recreated" gap lands would find no record of the range. A mark that does not land leaves the
// seen in memory, as "When no insert lands" does.
func (w *writer) markHeldSeen(ctx context.Context, key string, held seenState) error {
	quorum, err := w.readQuorum(ctx)
	if err != nil || quorum == 0 {
		return err
	}
	newest, err := w.newestMark(ctx, key)
	if err != nil {
		return err
	}
	m := mark{stream: key, filters: w.filterList, created: held.created, canaries: []string{}, prevCanaries: []string{}}
	if newest != nil {
		m = newest.clone()
		m.prevCanaries = slices.Clone(m.canaries)
	}
	m.seen, m.seenKey = held.seq, held.key
	if _, err := w.appendMark(ctx, loopRefresh, m, quorum); err != nil {
		slog.Warn("no mark of a key the stream no longer carries landed; the writer holds its seen in memory", "key", key, "error", err)
	}
	return nil
}
