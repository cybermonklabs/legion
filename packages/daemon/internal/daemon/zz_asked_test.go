package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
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

type zzStackBoard struct {
	*historyBoard
	on bool
}

func (b *zzStackBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if b.on && key == xpRoot {
		var names []string
		for _, m := range regexp.MustCompile(`daemon/internal/daemon\.(\([^)]*\)\.\w+|\w+)`).FindAllStringSubmatch(string(debug.Stack()), -1) {
			names = append(names, m[1])
		}
		fmt.Println("ZZV stack ends", strings.Join(names, " < "))
	}
	return b.historyBoard.WorkflowSnapshot(ctx, key)
}

func TestZZVerifying(t *testing.T) {
	t.Parallel()
	t.Run("stack", func(t *testing.T) {
		t.Parallel()
		h := newHistoryRig(t, rootEdit{field: "title", before: liveParent, after: liveParent})
		board := &zzStackBoard{historyBoard: h.served}
		h.w.dispatch, h.queue.client = board, board
		readOrders["in order"](h, []rootStep{provenClose, todoRoot, stopFromAbove})
		for range 2 {
			h.admit()
			h.list(false)
		}
		board.on = true
		fmt.Println("ZZV stack listing ends")
		h.list(false)
		fmt.Println("ZZV stack second listing ends")
		h.list(false)
		board.on = false
	})
	plain := rootEdit{field: "title", before: liveParent, after: liveParent}
	bound := rootEdit{field: "title", before: liveParent, after: liveParent, bound: true}
	rows := map[string][]rootStep{
		"stop asked": {stopFromAbove, askedTodo}, "close asked": {otherClose, askedTodo}, "close stop asked": {otherClose, stopFromAbove, askedTodo},
		"close stop person": {otherClose, stopFromAbove, todoRoot}, "proof stop asked": {provenClose, stopFromAbove, askedTodo},
		"park stop asked": {parkRoot, stopFromAbove, askedTodo},
	}
	for kind, edit := range map[string]rootEdit{"linked": plain, "bound": bound} {
		for _, gap := range []bool{false, true} {
			for name, steps := range rows {
				for _, order := range []string{"events", "last event", "last two events", "last listing", "only listing", "restart"} {
					t.Run(fmt.Sprintf("%s %t %s %s", kind, gap, name, order), func(t *testing.T) {
						t.Parallel()
						h := newHistoryRig(t, edit)
						hidden := h.store(editRoot)
						if gap {
							board := zzGapBoard{h.served, hidden.Revision}
							h.w.dispatch, h.queue.client = board, board
						} else {
							h.deliver(hidden)
						}
						for i, step := range steps {
							hint := h.store(step)
							last := i == len(steps)-1
							switch {
							case order == "events", order == "last event" && last, order == "last two events" && i >= len(steps)-2, order == "last listing" && !last:
								h.deliver(hint)
								h.admit()
							case last && order == "restart":
								h.restart()
								h.admit()
							case last:
								h.list(false)
								h.admit()
							}
						}
						h.list(false)
						h.admit()
						got, root := h.end(), h.issue()
						t.Errorf("ZZV asked %s gap=%t|%s|%s| ends %s gen=%d stopped %q at %d", kind, gap, name, order, got.Ends, root.Generation, root.StoppedBy, root.StopSeq)
					})
				}
			}
		}
	}
	for name, edit := range map[string]rootEdit{"bound behind the gap": {field: "parent", after: liveParent, binds: true}, "bound from the start": bound,
		"unlinked behind the gap": {field: "parent", before: liveParent}, "moved behind the gap": {field: "parent", before: liveParent, after: idleParent}} {
		t.Run("between "+name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, edit)
			h.deliver(h.store(begunBySome))
			h.admit()
			lost := h.store(rootStep{})
			linked := h.store(editRoot)
			board := zzGapBoard{h.served, lost.Revision}
			h.w.dispatch, h.queue.client = board, board
			h.deliver(linked)
			h.admit()
			h.deliver(h.store(stopFromAbove))
			h.admit()
			h.list(false)
			h.admit()
			h.deliver(h.store(todoRoot))
			h.admit()
			say := func(when string) {
				got, end := h.issue(), h.end()
				t.Errorf("ZZV between %s %s| ends %s gen=%d phase=%s status=%s lingers=%t until=%v hold=%v awaiting=%v handout=%d moved=%v slot=%t reserved=%t start=%q failing=%q", name, when, end.Ends,
					got.Generation, got.Phase, got.Status, got.Lingers(), got.LingerUntil, got.Hold, got.Awaiting, got.HandoutSeq, got.MovedAt, h.slotted(), h.reserved(), end.Start, end.Failing)
			}
			say("at once")
			for range 3 {
				h.list(false)
				h.admit()
			}
			say("after three listings")
			h.restart()
			h.admit()
			say("after a restart")
			h.deliver(h.store(rootStep{}))
			h.admit()
			say("after an edit")
			h.deliver(h.store(parkRoot))
			h.admit()
			h.deliver(h.store(todoRoot))
			h.admit()
			say("after a park and a todo")
		})
	}
}
