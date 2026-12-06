package api

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/pglisten"
)

// The list hub's intake of the event stream relay's marks (INFRA-7334). A list view whose kind an
// event can move (listKind.marks) reads again once an event that can move it commits: the relay
// hands the hub each committed event's mark once, as it commits, whatever older event write is
// still open (subscribeMarks, relayReadAhead), and the hub marks each view whose kind answers true
// for it, which then reads as its due time comes (listView.dueAt).
//
// The intake runs while a view whose kind takes marks stands, so a process whose list views take
// none starts no relay generation for them. It takes the mark feed on a goroutine of its own, as
// the delivery hub takes its feed (seedEvents and intake, delivery_live_hub_intake.go): the feed's
// subscription waits for the relay's first cursor when it starts a generation, which an open event
// write of this database holds back, and no view's snapshot waits on it. Each time the feed is
// taken, the first time and again after it closes (it fell its buffer behind, or the relay's
// generation ended on a reset of the log), the intake marks every view that takes marks: a view
// read before the feed stood may have missed an event that committed between its read and the
// feed's start, which no mark will carry.

// listMarkBuffer is the hub's slots on the relay's mark feed: a read ahead's page and an ordered
// page, maxEventReplay each, which one read of the relay can publish at once, so neither
// overflows an intake that was busy when they came.
const listMarkBuffer = 2 * maxEventReplay

// takeMarksLocked counts one more view whose kind takes marks, with the hub's lock held, and starts
// the mark intake for the first of them, on a context of its own under the hub's lifetime. Its
// caller has seen the hub open, so the Add follows no Wait (listHub.running).
func (h *listHub) takeMarksLocked() {
	h.marking++
	if h.marking > 1 {
		return
	}
	ctx, stop := context.WithCancel(h.lifetime)
	h.stopMarks = stop
	h.running.Add(1)
	go h.intakeMarks(ctx)
}

// leaveMarksLocked counts one view whose kind takes marks less, with the hub's lock held, and stops
// the mark intake with the last of them, which cancels its feed.
func (h *listHub) leaveMarksLocked() {
	h.marking--
	if h.marking == 0 && h.stopMarks != nil {
		h.stopMarks()
		h.stopMarks = nil
	}
}

// intakeMarks takes the relay's mark feed and hands each mark to the views that take marks, until
// ctx ends. A feed taken marks every view that takes marks first; a feed that closes is taken
// again; a subscription that fails is tried again after the listener's redial backoff.
func (h *listHub) intakeMarks(ctx context.Context) {
	defer h.running.Done()
	for attempt := 1; ; {
		feed, err := h.server.eventRelay.subscribeMarks(ctx, listMarkBuffer)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: the list hub could not take the event stream relay's marks; retrying", "error", err)
			if !waitFor(ctx, pglisten.RedialBackoff(attempt)) {
				return
			}
			attempt++
			continue
		}
		attempt = 1
		h.markWhere(func(*listView, listKind) bool { return true })
		h.note(listHubNote{what: "marks taken"})
		taken := h.applyMarks(ctx, feed.marks)
		feed.cancel()
		if !taken {
			return
		}
		h.note(listHubNote{what: "marks closed"})
	}
}

// applyMarks marks, for each mark of marks, every view whose kind answers true for it, until marks
// closes, which it answers true for, or ctx ends, false.
func (h *listHub) applyMarks(ctx context.Context, marks <-chan listMark) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case mark, open := <-marks:
			if !open {
				return true
			}
			h.markWhere(func(view *listView, kind listKind) bool { return kind.marks(view, mark) })
		}
	}
}

// markWhere marks every view whose kind takes marks and which which answers true for, under the
// hub's lock, and wakes the worker when it marked any.
func (h *listHub) markWhere(which func(view *listView, kind listKind) bool) {
	now := h.clock.Now()
	h.mu.Lock()
	marked := 0
	for _, view := range h.views {
		if kind := h.kinds[view.kind]; kind.marks != nil && which(view, kind) {
			view.markLocked(now)
			marked++
		}
	}
	h.mu.Unlock()
	if marked > 0 {
		signal(h.wake)
	}
}
