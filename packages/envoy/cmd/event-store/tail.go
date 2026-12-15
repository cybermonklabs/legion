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
		t.running = true
		w.tail, started = t, true
	})
	if started {
		w.wakeTail()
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
			w.tail = tailState{running: true, key: info.key, q: info.last, qKey: lastKey, created: info.created, fromSetup: true}
		})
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
// newest batch first.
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
		w.tail = tailState{running: true, key: t.key, q: info.last, qKey: lastKey, created: info.created, fromSetup: w.tail.fromSetup}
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
		}
	})
	slog.Warn("the tail's anchor changed; the tail starts again at the stream's last sequence", "key", t.key, "old_q", t.q, "q", info.last)
	return nil
}

// tailOutcome is what one tail round did.
type tailOutcome struct {
	// ran: a tail was running and this round read the stream.
	ran       bool
	restarted bool
	stopped   bool
	read      int
	q         uint64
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
		_, stored := w.insertBatch(ctx, loopTail, read.rows, quorum, &w.tailBody)
		if !stored {
			out.stalled = true
			return out, nil
		}
		w.noteStored(t.key, read.through)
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
		case out.restarted || out.behind && !out.stalled:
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

// rereadWindow reads one window of the newest-first re-read a tail restart left to p's loop: the
// highest fetchBatch sequences of (lo, hi] not read yet, inserted with quorum when it holds and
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
		if _, stored := w.insertBatch(ctx, loopReread, read.rows, quorum, &w.roundBody); !stored {
			return rereadOutcome{remaining: true, stalled: true}, nil
		}
		w.noteStored(window.key, read.through)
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
