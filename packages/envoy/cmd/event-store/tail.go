package main

import (
	"context"
	"log/slog"
	"time"
)

// startTail starts the tail at t's position unless one already runs for t's key (rule 7): a
// tail that starts takes q from the b of the batch whose quorum failed, or from the L of the info
// that found p behind.
func (w *writer) startTail(t tailState) {
	started := false
	w.locked(func() {
		if w.tail.running && w.tail.key == t.key {
			return
		}
		t.running, t.covers = true, t.q
		w.tail, started = t, true
	})
	if started {
		slog.Info("a tail starts", "key", t.key, "q", t.q)
		w.wakeTail()
	}
}

// rereadBelowTail is rule 7 for the range a running tail never reads: a batch of p that ended at
// b missed its quorum while a tail of key, started at the L of an earlier info, runs above b. p
// cannot move past b without quorum, so (b, covers] would wait for quorum; p's loop reads it
// instead, newest first, inserted with quorum when it holds and under rule 7 when it does not.
func (w *writer) rereadBelowTail(key string, b uint64) {
	var hi uint64
	w.locked(func() {
		if !w.tail.running || w.tail.key != key || w.tail.covers <= b {
			return
		}
		hi = w.tail.covers
		if w.reread != nil && w.reread.key == key {
			w.reread.lo = min(w.reread.lo, b)
		} else {
			w.reread = &rereadRange{key: key, lo: b, hi: hi}
		}
		w.tail.covers = b
	})
	if hi > 0 {
		slog.Info("a batch of p missed its quorum below the tail; p's loop reads the range up to the tail's start again, newest first", "key", key, "from", b, "through", hi)
	}
}

func (w *writer) wakeTail() {
	select {
	case w.tailWake <- struct{}{}:
	default:
	}
}

// setupTail is setup's part of rule 7: a running tail of the key goes on where it is; one starts
// at the stream's last sequence when none runs; one whose anchor changed starts again.
func (w *writer) setupTail(ctx context.Context, info streamInfo, d *deletes) error {
	var t tailState
	w.locked(func() { t = w.tail })
	if !t.running || t.key != info.key {
		lastKey, err := w.stream.keyAt(ctx, info.last)
		if err != nil {
			return err
		}
		w.locked(func() {
			w.tail = tailState{running: true, key: info.key, q: info.last, qKey: lastKey, created: info.created, fromSetup: true, covers: info.last}
		})
		slog.Info("a tail starts at the stream's last sequence", "key", info.key, "q", info.last)
		w.wakeTail()
		return nil
	}
	holds, deleted, err := w.anchorHolds(ctx, t.q, t.qKey, t.created, info, d)
	if err != nil {
		return err
	}
	if !holds {
		return w.restartTail(ctx, t)
	}
	if deleted {
		w.locked(func() {
			if w.tail.key == t.key && w.tail.q == t.q {
				w.tail.qKey = ""
			}
		})
	}
	return nil
}

// restartTail starts tail t again at the stream's last sequence, read now: an L read before a
// restore can point into the replaced history. The restart jumps over the range between the old
// q and that L, which holds the new messages at reused sequences, so (p, L] is read once more,
// newest batch first. The restore may still be loading, so the tail follows L until it stops
// growing (followRestore).
func (w *writer) restartTail(ctx context.Context, t tailState) error {
	info, err := w.stream.info(ctx)
	if err != nil {
		return err
	}
	if info.key != t.key {
		w.locked(func() {
			if w.tail.key == t.key {
				w.tail.running = false
			}
		})
		return nil
	}
	lastKey, err := w.stream.keyAt(ctx, info.last)
	if err != nil {
		return err
	}
	w.locked(func() {
		w.tail = tailState{running: true, key: t.key, q: info.last, qKey: lastKey, created: info.created, fromSetup: w.tail.fromSetup, restarting: true, lastL: info.last, covers: info.last}
		var lo uint64
		if w.ready && w.current == t.key {
			lo = w.p
		}
		if w.reread != nil && w.reread.key == t.key {
			lo = min(lo, w.reread.lo)
		}
		w.reread = nil
		if lo < info.last {
			w.reread = &rereadRange{key: t.key, lo: lo, hi: info.last}
			w.tail.covers = lo
		}
	})
	slog.Warn("the tail's anchor changed; the tail starts again at the stream's last sequence", "key", t.key, "old_q", t.q, "q", info.last)
	return nil
}

// followRestore is a restarted tail's round while the stream's last sequence grows by more than
// a batch between two of its info reads, as it does while a restore still loads: q moves to the
// new L and the re-read's top with it, so what the restore appends is read newest batch first,
// with the new messages above it, rather than forward by the tail ahead of them. It reports
// whether it moved; once L grows by a batch or less, the restart is over and the tail reads on
// from q as before.
func (w *writer) followRestore(ctx context.Context, t tailState, info streamInfo) (bool, error) {
	if info.last-min(info.last, t.lastL) <= fetchBatch {
		w.locked(func() {
			if w.tail.running && w.tail.key == t.key && w.tail.q == t.q {
				w.tail.restarting = false
			}
		})
		return false, nil
	}
	lastKey, err := w.stream.keyAt(ctx, info.last)
	if err != nil {
		return false, err
	}
	w.locked(func() {
		if !w.tail.running || w.tail.key != t.key || w.tail.q != t.q {
			return
		}
		w.tail.q, w.tail.qKey, w.tail.created, w.tail.lastL = info.last, lastKey, info.created, info.last
		lo := t.q
		if w.reread != nil && w.reread.key == t.key {
			lo = min(lo, w.reread.lo)
		}
		// A new range, not the old one changed in place, so a window p's loop is reading drops
		// its progress and starts again at the new top.
		w.reread = &rereadRange{key: t.key, lo: lo, hi: info.last}
	})
	slog.Warn("the stream grows by more than a batch after the tail's restart; the tail follows its last sequence", "key", t.key, "old_q", t.q, "q", info.last)
	return true, nil
}

// tailOutcome is what one tail round did.
type tailOutcome struct {
	// ran: a tail was running and this round read the stream.
	ran       bool
	restarted bool
	// followed: a restarted tail moved q to the stream's last sequence, which grew by more than a
	// batch since its previous read.
	followed bool
	stopped  bool
	read     int
	q        uint64
	// behind: q is still more than one batch below the stream's last sequence.
	behind bool
	// stalled: q did not move, because no address stored the round's rows or a get failed before
	// the round took any.
	stalled bool
}

// tailRound is one round of rule 7's tail: the tail's own anchor checked as in step 2.3, then a
// read of at most one batch after q, inserted with quorum when it holds and under rule 7 when it
// does not. It stops the tail once p reaches q. No mark claims what it stores, and q never moves
// past rows no address stored.
func (w *writer) tailRound(ctx context.Context) (tailOutcome, error) {
	var out tailOutcome
	var t tailState
	stop := false
	w.locked(func() {
		t = w.tail
		if t.running && w.ready && (w.current != t.key || w.p >= t.q) {
			w.tail.running, stop = false, true
		}
	})
	if !t.running || stop {
		if stop {
			slog.Info("the tail stops: p reached it, or the writer moved to another key", "key", t.key, "q", t.q)
		}
		out.stopped = stop
		return out, nil
	}
	quorum, err := w.readQuorum(ctx)
	if err != nil {
		return out, err
	}
	info, err := w.stream.info(ctx)
	if err != nil {
		return out, err
	}
	if info.key != t.key {
		w.locked(func() {
			if w.tail.key == t.key {
				w.tail.running = false
			}
		})
		out.stopped = true
		return out, nil
	}
	out.ran = true
	holds, deleted, err := w.anchorHolds(ctx, t.q, t.qKey, t.created, info, &deletes{w: w})
	if err != nil {
		return out, err
	}
	if !holds {
		out.restarted = true
		return out, w.restartTail(ctx, t)
	}
	if deleted {
		t.qKey = ""
	}
	if t.restarting {
		followed, err := w.followRestore(ctx, t, info)
		if err != nil {
			return out, err
		}
		if followed {
			out.followed, out.q = true, info.last
			return out, nil
		}
	}
	read := w.readBatch(ctx, loopTail, w.tailRows, t.q, info.last)
	w.tailRows = read.rows
	if read.failed != nil {
		slog.Warn("a get of the tail failed; its batch ends before it", "error", read.failed)
	}
	lastKey := ""
	if read.through == info.last && (len(read.rows) == 0 || read.rows[len(read.rows)-1].seq != info.last) {
		if lastKey, err = w.stream.keyAt(ctx, info.last); err != nil {
			return out, err
		}
	}
	qKey := read.throughKey(t.q, t.qKey, info.last, lastKey)
	out.read, out.q = len(read.rows), t.q
	if read.failed != nil && len(read.rows) == 0 {
		out.stalled = true
		return out, nil
	}
	if len(read.rows) > 0 {
		landed, stored := w.insertBatch(ctx, loopTail, read.rows, quorum, &w.tailBody)
		if !stored {
			out.stalled = true
			return out, nil
		}
		if !landed {
			w.noteFallback(t.key, read.rows[0].seq, read.through)
		}
	}
	out.q = read.through
	out.behind = info.last-min(info.last, read.through) > fetchBatch
	w.locked(func() {
		if w.tail.running && w.tail.key == t.key && w.tail.q == t.q {
			w.tail.q, w.tail.qKey, w.tail.created = read.through, qKey, info.created
		}
	})
	return out, nil
}

// tailLoop runs tail rounds while a tail runs: the next at once while q is more than one batch
// below the stream's last sequence, otherwise at most tailPace after the last. It never waits on
// p's catch-up, and it stores nothing while rule 1 has stopped the writer.
func (w *writer) tailLoop(ctx context.Context) {
	for ctx.Err() == nil {
		var running bool
		w.locked(func() { running = w.tail.running })
		if !running || w.ch.stopped() != nil {
			w.tailPause(ctx, w.timing.tailPace)
			continue
		}
		out, err := w.tailRound(ctx)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				slog.Warn("tail round", "error", err)
			}
			w.tailPause(ctx, w.timing.tailPace)
		case out.restarted || out.followed || out.behind && !out.stalled:
		default:
			w.tailPause(ctx, w.timing.tailPace)
		}
	}
}

// tailPause waits d, or until a tail starts.
func (w *writer) tailPause(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-w.tailWake:
	case <-timer.C:
	}
}

// rereadOutcome is what one window of a newest-first re-read did.
type rereadOutcome struct {
	// remaining: the re-read is not done.
	remaining bool
	// stalled: no address stored the window's rows, so it is read again.
	stalled bool
}

// rereading reports whether a newest-first re-read of the current key waits.
func (w *writer) rereading() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reread != nil && w.reread.key == w.current
}

// rereadWindow reads one window of the newest-first re-read that a tail restart, or a batch of p
// that missed its quorum below a running tail, left to p's loop: the highest fetchBatch sequences
// of (lo, hi] not read yet, inserted with quorum when it holds and
// under rule 7 when it does not. The new messages at reused sequences lie at the top of the range,
// so they are stored before the backlog below them; re-sending the rest costs nothing, because
// events.bus collapses them by message_key. p's own reading goes back to its order only after the
// whole range is read.
func (w *writer) rereadWindow(ctx context.Context) (rereadOutcome, error) {
	var r *rereadRange
	var window rereadRange
	w.locked(func() {
		if w.reread != nil && w.reread.key == w.current {
			r, window = w.reread, *w.reread
		}
	})
	if r == nil {
		return rereadOutcome{}, nil
	}
	quorum, err := w.readQuorum(ctx)
	if err != nil {
		return rereadOutcome{remaining: true}, err
	}
	if !window.started {
		window.windowLo = max(window.lo, window.hi-min(window.hi, fetchBatch))
		window.from, window.started = window.windowLo, true
	}
	window.from = max(window.from, window.lo)
	read := w.readBatch(ctx, loopReread, w.roundRows, window.from, window.hi)
	w.roundRows = read.rows
	if len(read.rows) > 0 {
		w.flushGaps(ctx, loopReread, quorum)
		landed, stored := w.insertBatch(ctx, loopReread, read.rows, quorum, &w.roundBody)
		if !stored {
			return rereadOutcome{remaining: true, stalled: true}, nil
		}
		if !landed {
			w.noteFallback(window.key, read.rows[0].seq, read.through)
		}
	}
	if read.failed != nil {
		slog.Warn("a get of the re-read failed; its window is read on from there", "error", read.failed)
		if len(read.rows) == 0 {
			return rereadOutcome{remaining: true, stalled: true}, nil
		}
	}
	if read.exhausted {
		window.hi, window.started = window.windowLo, false
	} else {
		window.from = read.through
	}
	out := rereadOutcome{remaining: window.hi > window.lo}
	w.locked(func() {
		if w.reread != r {
			out.remaining = true
			return
		}
		if out.remaining {
			*w.reread = window
		} else {
			w.reread = nil
		}
	})
	return out, nil
}
