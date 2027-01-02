package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type zzGapBoard struct {
	*historyBoard
	lacks int64
}

func (b zzGapBoard) without(events []json.RawMessage) []json.RawMessage {
	return slices.DeleteFunc(slices.Clone(events), func(raw json.RawMessage) bool {
		var event struct {
			Seq int64 `json:"seq"`
		}
		return json.Unmarshal(raw, &event) == nil && event.Seq == b.lacks
	})
}

func (b zzGapBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := b.historyBoard.EventsPage(ctx, key, after)
	if key == xpRoot {
		page.Events = b.without(page.Events)
	}
	return page, err
}

func (b zzGapBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	events, err := b.historyBoard.EventsAfter(ctx, key, after)
	if key == xpRoot {
		events = b.without(events)
	}
	return events, err
}

func TestZZVerifying(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]rootEdit{"bound behind the gap": {field: "parent", after: liveParent, binds: true}, "bound from the start": {field: "title", before: liveParent, after: liveParent, bound: true},
		"unlinked behind the gap": {field: "parent", before: liveParent}} {
		for _, began := range []string{"park and todo", "runs"} {
			for _, link := range []string{"link delivered", "link by a listing", "link delivered and listed"} {
				t.Run(name+" "+began+" "+link, func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, edit)
					if began != "runs" {
						h.deliver(h.store(parkRoot))
						h.admit()
						h.deliver(h.store(todoRoot))
						h.admit()
					}
					h.deliver(h.store(begunBySome))
					h.admit()
					lost := h.store(rootStep{})
					linked := h.store(editRoot)
					board := zzGapBoard{h.served, lost.Revision}
					h.w.dispatch, h.queue.client = board, board
					if link != "link by a listing" {
						h.deliver(linked)
					}
					if link != "link delivered" {
						h.list(false)
					}
					h.admit()
					h.deliver(h.store(stopFromAbove))
					h.admit()
					for range 2 {
						h.list(false)
						h.admit()
					}
					h.deliver(h.store(todoRoot))
					h.admit()
					say := func(when string) {
						got := h.issue()
						end := h.readEnd()
						t.Errorf("ZZV between %s %s %s %s| ends %s gen=%d phase=%s status=%s shown=%s lingers=%t slot=%t reserved=%t start=%q failing=%d", name, began, link, when, end.Ends,
							got.Generation, got.Phase, got.Status, got.DispatchStatus, got.Lingers(), h.slotted(), h.reserved(), end.Start, len(h.failing))
					}
					say("0 at once")
					for i := range 3 {
						h.list(false)
						h.admit()
						say(fmt.Sprintf("%d after a listing", i+1))
					}
					h.deliver()
					say("4 after an empty delivery")
					for i := range 3 {
						h.list(false)
						h.admit()
						say(fmt.Sprintf("%d after a listing", i+5))
					}
					h.restart()
					h.admit()
					say("8 after a restart")
				})
			}
		}
	}
}
