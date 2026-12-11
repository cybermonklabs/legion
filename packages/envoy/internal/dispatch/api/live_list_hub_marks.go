package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// The list hub's intake of the event stream relay's marks. A list view whose kind an event can
// move (listKind.marks) reads again once an event that can move it commits: the relay hands the
// hub each committed event's mark once, as it commits, whatever older event write is still open
// (subscribeMarks, relayReadAhead), and the hub marks each view whose kind answers true for it,
// which then reads as its due time comes (listView.dueAt).
//
// The intake runs while a view whose kind takes marks stands, so a process whose list views take
// none starts no relay generation for them. It takes the mark feed on a goroutine of its own, as
// the delivery hub takes its feed (seedEvents and intake, delivery_live_hub_intake.go): the feed's
// subscription waits for the relay's first cursor when it starts a generation, which an open event
// write of this database holds back, and no view's snapshot waits on it. Each time the feed is
// taken, the first time and again after it closes (it fell its buffer behind, or the relay's
// generation ended on a reset of the log), the intake marks every view that takes marks: a view
// read before the feed stood may have missed an event that committed between its read and the
// feed's start, which no mark will carry. It tells each such view's kind first (listKind.missed),
// so a kind that reads again only what a mark named reads that view whole. For the same reason it
// then resolves again what the reader of each view of a kind that resolves its views again
// (listKind.reresolve) may see.
//
// A view is held under the fingerprint of its reader's viewer as its first subscription resolved
// it (listViewKey), and its reads bind that viewer. A mark that can move what a reader may see
// (an access change, listKind.reresolve) does not mark an Inbox view. An agents view takes it to
// judge every session again. The intake also resolves the viewer of each subscription of the
// kind's views again and moves each subscription whose fingerprint moved to the view of its new
// key (moveViewers), made for it where none stands, which reads at once with the new viewer.
// Its first answer to a moved subscription is the delta against the rows the page holds, which
// drops each row the reader may no longer read. Each subscription is resolved by its own caller,
// since two credentials of one reader that saw alike before the change may see otherwise after it.
// A subscription whose caller's viewer the intake cannot read again ends with an ended frame
// (liveEndedDropped), rather than keep the viewer it had, which may see more than its caller does
// now: its page subscribes it again at once, and that Subscribe resolves the viewer afresh.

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
// ctx ends. A feed taken marks every view that takes marks first; a feed that closes is replaced
// before it is cancelled, keeping the relay's generation running as the delivery hub does
// (intake). A subscription that fails is tried again after the listener's redial backoff.
func (h *listHub) intakeMarks(ctx context.Context) {
	defer h.running.Done()
	var feed relaySubscription
	var held bool
	defer func() {
		if held {
			feed.cancel()
		}
	}()
	for attempt := 1; ; {
		next, err := h.server.eventRelay.subscribeMarks(ctx, listMarkBuffer)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: the list hub could not take the event stream relay's marks; retrying", "error", err)
			if clock.Real().Sleep(ctx, pglisten.RedialBackoff(attempt)) != nil {
				return
			}
			attempt++
			continue
		}
		if held {
			feed.cancel()
		}
		feed, held = next, true
		attempt = 1
		h.markWhere(func(view *listView, kind listKind) bool {
			if kind.marks == nil {
				return false
			}
			if kind.missed != nil {
				kind.missed(view)
			}
			return true
		})
		h.moveViewers(ctx, func(kind listKind) bool { return kind.reresolve != nil })
		h.note(listHubNote{what: "marks taken"})
		if !h.applyMarks(ctx, feed.marks) {
			return
		}
		h.note(listHubNote{what: "marks closed"})
	}
}

// applyMarks marks, for each mark of marks, every view whose kind answers true for it, and moves
// the subscriptions of the views whose kind resolves its views again for it (moveViewers), until
// marks closes, which it answers true for, or ctx ends, false.
func (h *listHub) applyMarks(ctx context.Context, marks <-chan listMark) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case mark, open := <-marks:
			if !open {
				return true
			}
			marked := h.markWhere(func(view *listView, kind listKind) bool {
				// The last old view can end and a new view stand while this intake waits for
				// the hub's lock. Its cancellation must be checked under that lock, before
				// handing a buffered mark to any view the old intake does not own.
				if ctx.Err() != nil || kind.marks == nil {
					return false
				}
				h.recordMarkLocked(view, mark.ID)
				return kind.marks(view, mark)
			})
			if ctx.Err() != nil {
				return false
			}
			moved := h.moveViewers(ctx, func(kind listKind) bool { return kind.reresolve != nil && kind.reresolve(mark) })
			h.note(listHubNote{what: "mark", event: mark.ID, marked: marked, moved: moved})
		}
	}
}

// listViewerMove is one subscription moveViewers resolved again: the viewer its caller may see
// now, and that viewer's fingerprint.
type listViewerMove struct {
	sub         *listSub
	viewer      model.Viewer
	fingerprint string
}

// moveViewers resolves again what the caller of each subscription of the views whose kind which
// answers true for may see (listViewer, outside the hub's lock), and hands moveSubs each viewer it
// read and each subscription whose viewer it could not read, which moveSubs ends. It answers how
// many subscriptions moved. It counts each pass (listHub.resolved) when any kind answers true,
// whether any view stands or not, so a Subscribe whose resolution the pass began after resolves
// again.
func (h *listHub) moveViewers(ctx context.Context, which func(kind listKind) bool) int {
	h.mu.Lock()
	counted := false
	for _, kind := range h.kinds {
		if which(kind) {
			counted = true
			break
		}
	}
	if !counted {
		h.mu.Unlock()
		return 0
	}
	h.resolved++
	kinds := map[*listSub]string{}
	for _, view := range h.views {
		if which(h.kinds[view.kind]) {
			for sub := range view.subs {
				kinds[sub] = view.kind
			}
		}
	}
	h.mu.Unlock()
	var moves []listViewerMove
	var unresolved []*listSub
	for sub, kind := range kinds {
		viewer, err := h.server.listViewer(ctx, sub.actor)
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			slog.Warn("dispatch: a list view could not resolve again what its reader may see; its subscription ends", "kind", kind, "error", err)
			unresolved = append(unresolved, sub)
			continue
		}
		moves = append(moves, listViewerMove{sub: sub, viewer: viewer, fingerprint: listViewerFingerprint(viewer)})
	}
	return h.moveSubs(moves, unresolved, h.clock.Now())
}

// moveSubs moves each subscription of moves whose view is held under another fingerprint than its
// move's, and which still follows that view, to the view of its new key (attachLocked), made at now
// where none is held, and answers how many it moved. It ends each subscription of unresolved that
// its conn still holds: it drops it (dropLocked) and sends it an ended frame (liveEndedDropped).
// Each view it made starts before the source of a view it left with no subscription stops.
func (h *listHub) moveSubs(moves []listViewerMove, unresolved []*listSub, now time.Time) int {
	var made []*listView
	var stops []func()
	moved := 0
	h.mu.Lock()
	for _, move := range moves {
		sub, from := move.sub, move.sub.view
		if _, follows := from.subs[sub]; !follows || from.key.viewer == move.fingerprint {
			continue
		}
		key := from.key
		key.viewer = move.fingerprint
		delete(from.subs, sub)
		made = h.attachLocked(sub, key, move.viewer, from.view, now, made)
		// The view it moved to counts in marking already, so a view this leaves empty never
		// stops the intake this runs on.
		stops = h.releaseViewLocked(from, stops)
		moved++
	}
	for _, sub := range unresolved {
		if h.conns[sub.conn][sub.id] != sub {
			continue
		}
		stops = h.dropLocked(sub.conn, sub.id, stops)
		sub.conn.Send(liveEnded(sub.id, liveEndedDropped))
	}
	h.mu.Unlock()
	h.startMade(made)
	for _, stop := range stops {
		stop()
	}
	return moved
}
