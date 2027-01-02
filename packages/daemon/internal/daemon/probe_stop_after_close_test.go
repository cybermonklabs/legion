package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestProbeAStopAfterACloseThatWasNotRead(t *testing.T) {
	t.Parallel()
	type follow struct {
		name  string
		steps []rootStep
	}
	for _, parent := range []string{"", liveParent} {
		for _, closing := range []struct {
			name string
			step rootStep
		}{{"V", provenClose}, {"C", otherClose}} {
			for _, hidden := range []bool{false, true} {
				for _, stop := range []struct {
					name string
					step rootStep
				}{{"P", parkRoot}, {"Ps", sessionPark}, {"U", unlabelled}} {
					follows := []follow{{"-", nil}, {"T", []rootStep{todoRoot}}, {"Ts", []rootStep{sessionTodo}}, {"Ta", []rootStep{askedTodo}}}
					if stop.name == "U" {
						follows = []follow{{"-", nil}, {"L", []rootStep{relabelled}}, {"L P T", []rootStep{relabelled, parkRoot, todoRoot}}, {"L Ts", []rootStep{relabelled, sessionTodo}}}
					}
					for _, next := range follows {
						for _, order := range []string{"in order", "close unread", "stop listed", "all listed"} {
							gap := ""
							if hidden {
								gap = " gap"
							}
							name := fmt.Sprintf("%s%s %s %s", closing.name, gap, stop.name, next.name)
							t.Run(fmt.Sprintf("%s, %s, parent %q", name, order, parent), func(t *testing.T) {
								t.Parallel()
								h := newHistoryRig(t, rootEdit{field: "title", before: parent, after: parent})
								lacks := int64(0)
								take := func(hint intake.IssueHint, byListing bool) {
									if byListing {
										h.list(false)
									} else {
										h.deliver(hint)
									}
									h.admit()
								}
								first := h.store(closing.step)
								if hidden {
									lacks = h.store(editRoot).Revision
								}
								board := probeStopBoard{h.served, lacks}
								h.w.dispatch, h.queue.client = board, board
								if order == "in order" {
									take(first, false)
								}
								hint := h.store(stop.step)
								take(hint, order == "stop listed" || order == "all listed")
								between := h.issue()
								for _, step := range next.steps {
									take(h.store(step), order == "all listed")
								}
								h.list(false)
								h.admit()
								got := h.end()
								t.Errorf("PROBE|%s|%s|%s|%s|start %.60q|phase %s|gen %d|status %s/%s|closed %t|stopped %q by %q then %q|slot %t|cursor %d|failing %.110q|END", name, order, parent,
									got.Ends, got.Start, got.Phase, got.Generation, got.Status, got.DispatchStatus, got.ClosedOnChecks, between.Status, between.StoppedBy, got.StoppedBy, got.Slotted, got.Cursor, got.Failing)
							})
						}
					}
				}
			}
		}
	}
}

type probeStopBoard struct {
	*historyBoard
	lacks int64
}

func (b probeStopBoard) without(events []json.RawMessage) []json.RawMessage {
	return slices.DeleteFunc(slices.Clone(events), func(raw json.RawMessage) bool {
		var event struct {
			Seq int64 `json:"seq"`
		}
		return json.Unmarshal(raw, &event) == nil && event.Seq == b.lacks
	})
}

func (b probeStopBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := b.historyBoard.EventsPage(ctx, key, after)
	if key == xpRoot {
		page.Events = b.without(page.Events)
	}
	return page, err
}

func (b probeStopBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	events, err := b.historyBoard.EventsAfter(ctx, key, after)
	if key == xpRoot {
		events = b.without(events)
	}
	return events, err
}
