package api

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// work starts each list view's read once it is due, at most listViewReaders at once, until the
// lifetime ends. One timer, armed again after every pass, wakes it at the earliest moment a view
// is due; a view made or marked, and a read's end, wake it too.
func (h *listHub) work() {
	defer h.running.Done()
	var timer hubTimer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		next, ok := h.startDue()
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		if ok {
			timer = h.clock.At(next, func() { signal(h.wake) })
		}
		h.note(listHubNote{what: "wait", at: next})
		select {
		case <-h.lifetime.Done():
			return
		case <-h.wake:
		}
	}
}

// startDue starts the read of each view that is due, the earliest due first, while the pool has
// room, and answers the earliest moment a view not yet due will be. A due view the pool has no
// room for waits for the end of a read, which wakes the worker; it arms no timer.
func (h *listHub) startDue() (time.Time, bool) {
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	type dueView struct {
		view *listView
		at   time.Time
	}
	var due []dueView
	var next time.Time
	for _, view := range h.views {
		at, ok := view.dueAt(h.kinds[view.kind].floor)
		switch {
		case !ok:
		case at.After(now):
			if next.IsZero() || at.Before(next) {
				next = at
			}
		default:
			due = append(due, dueView{view: view, at: at})
		}
	}
	slices.SortFunc(due, func(a, b dueView) int { return a.at.Compare(b.at) })
	for _, each := range due {
		if h.reading >= listViewReaders {
			h.note(listHubNote{what: "pool full", view: each.view.key})
			break
		}
		h.startReadLocked(each.view, now)
	}
	return next, !next.IsZero()
}

// dueAt is when the view reads next: a marked view once no mark has come for viewQuiet, or
// viewMaxWait after its first mark, whichever is sooner (at once for its first read), and no
// sooner than floor after its last read began, nor than a failed read's retry. A view that is not
// marked, or whose read runs, is due at no moment: a mark during a read leaves it marked, so it
// reads once more after that read ends.
func (view *listView) dueAt(floor time.Duration) (time.Time, bool) {
	if !view.marked || view.reading {
		return time.Time{}, false
	}
	at := view.lastMark.Add(viewQuiet)
	if latest := view.firstMark.Add(viewMaxWait); latest.Before(at) {
		at = latest
	}
	if view.immediate {
		at = view.firstMark
	}
	if !view.lastRead.IsZero() {
		if floored := view.lastRead.Add(floor); floored.After(at) {
			at = floored
		}
	}
	if view.notBefore.After(at) {
		at = view.notBefore
	}
	return at, true
}

// startReadLocked starts a read of view at now on a goroutine of its own: it takes the view's
// marks over, so a mark from here on reads the view again once this read ends.
func (h *listHub) startReadLocked(view *listView, now time.Time) {
	view.marked, view.immediate, view.reading, view.lastRead = false, false, true, now
	h.reading++
	h.running.Add(1)
	go h.read(view)
}

// read reads view's body with its kind's read, encodes it once with the kind's classes, keeps what
// the kind kept of the read (listView.state), rechecks the dependency marks held during the read
// against that state, and answers each subscription by its own held revisions (answerLocked).
// A read that failed marks the view again, to read once listViewRetry has passed. The answer of a
// view whose last subscription ended while it read goes nowhere. The read is counted before any
// frame it answers goes out, so a page that has its frame finds the read counted.
func (h *listHub) read(view *listView) {
	defer h.running.Done()
	defer signal(h.wake)
	kind := h.kinds[view.kind]
	h.note(listHubNote{what: "read begin", view: view.key})
	answer, err := listViewRead(kind, view)
	var encoded deliveryLiveEncoded
	if err == nil {
		if answer.source != "" {
			h.countRead(view.kind, answer.source, view.reader)
		}
		encoded, _, err = encodeDeliveryBody(view.kind, kind.classes, answer.body)
	}
	now := h.clock.Now()
	h.mu.Lock()
	h.reading--
	view.reading = false
	pending := view.pendingMarks
	view.pendingMarks = nil
	switch {
	case view.dropped:
	case err != nil:
		if h.lifetime.Err() == nil {
			slog.Warn("dispatch: list view read failed; retrying", "kind", view.kind, "error", err)
		}
		view.markLocked(now)
		view.notBefore = now.Add(listViewRetry)
	default:
		view.body, view.state = &encoded, answer.state
		if !view.marked {
			for _, mark := range pending {
				if kind.marks(view, mark) {
					view.markLocked(now)
					break
				}
			}
		}
		for sub := range view.subs {
			h.answerLocked(sub)
		}
	}
	h.mu.Unlock()
	h.note(listHubNote{what: "read end", view: view.key})
}

// listViewRead is kind's read of view, on a context of the view's own that ends with it and is
// marked for the pool, so the read takes one connection beside every other read.
func listViewRead(kind listKind, view *listView) (listViewAnswer, error) {
	ctx, err := store.ForConcurrentRead(view.ctx)
	if err != nil {
		return listViewAnswer{}, err
	}
	return kind.read(ctx, view)
}

// answerLocked sends sub what it needs to hold its view's body: its snapshot, with seq 1, when it
// holds nothing; else the delta against the revisions it holds at its next seq, once anything
// differs, and for its first answer after a resume even when nothing does, so a resume is always
// answered by exactly one frame.
func (h *listHub) answerLocked(sub *listSub) {
	body := sub.view.body
	if !sub.answered && !sub.resumed {
		sub.seq, sub.revs, sub.answered = 1, body.revs, true
		h.send(sub.view.kind, sub.conn, "snapshot", body.snapshot(sub.id, sub.seq, nil))
		return
	}
	delta, changed := diffDeliveryBody(*body, sub.revs)
	if !changed {
		if sub.answered {
			return
		}
		// diffDeliveryBody answers no frame where nothing differs, and a resume is answered all
		// the same: with a delta that changes nothing.
		delta = DeliveryLiveDelta{
			Type: "delta", Set: map[string]json.RawMessage{}, Items: map[string]DeliveryLiveItemChanges{},
			Maps: map[string]map[string]json.RawMessage{}, Counts: map[string]map[string]map[string]*int{},
		}
	}
	sub.seq++
	sub.revs, sub.answered = body.revs, true
	delta.Sub, delta.Seq = sub.id, strconv.FormatInt(sub.seq, 10)
	h.send(sub.view.kind, sub.conn, "delta", delta)
}

// send encodes frame once, counts it and its bytes by kind and by type (snapshot or delta), and
// queues those bytes on conn, which writes them as they are (liveEncodedFrame). A frame of the
// delivery views' types always encodes, so a failure is a bug, logged, and sends nothing.
func (h *listHub) send(kind string, conn deliveryLiveConn, frameType string, frame any) {
	data, err := json.Marshal(frame)
	if err != nil {
		slog.Error("dispatch: a list view's frame did not encode", "kind", kind, "frame", frameType, "error", err)
		return
	}
	if !conn.Send(liveEncodedFrame(data)) {
		return
	}
	labels := [2][2]string{{"kind", kind}, {"frame", frameType}}
	h.counters.frames.Inc(labels[:]...)
	h.counters.frameBytes.Add(int64(len(data)), labels[:]...)
}
