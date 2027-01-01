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

func TestProbeACloseThatTheLogStillShowsBesideAGap(t *testing.T) {
	t.Parallel()
	for _, bound := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			steps []rootStep
			lacks int
			taken int
		}{
			{"whole log: V Ta", []rootStep{provenClose, askedTodo}, -1, 0},
			{"whole log: V Ta edit edit", []rootStep{provenClose, askedTodo, editRoot, editRoot}, -1, 0},
			{"gap V Ta", []rootStep{editRoot, provenClose, askedTodo}, 0, 0},
			{"V gap Ta", []rootStep{provenClose, editRoot, askedTodo}, 1, 0},
			{"V(taken) gap Ta", []rootStep{provenClose, editRoot, askedTodo}, 1, 1},
			{"gap V gap Ta", []rootStep{editRoot, provenClose, editRoot, askedTodo}, 2, 0},
			{"V gap Nb Ta", []rootStep{provenClose, editRoot, stopFromAbove, askedTodo}, 1, 0},
			{"V Ta gap edit", []rootStep{provenClose, askedTodo, editRoot, editRoot}, 2, 0},
			{"V gap T", []rootStep{provenClose, editRoot, todoRoot}, 1, 0},
			{"gap Ta", []rootStep{editRoot, askedTodo}, 0, 0},
			{"V T gap Ta", []rootStep{provenClose, todoRoot, editRoot, askedTodo}, 2, 0},
		} {
			for _, order := range []string{"event", "listed", "restarted"} {
				t.Run(fmt.Sprintf("%s, %s, bound %t", tc.name, order, bound), func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, rootEdit{field: "title", before: liveParent, after: liveParent, bound: bound})
					var todo intake.IssueHint
					lacks := int64(0)
					for i, step := range tc.steps {
						hint := h.store(step)
						if i == tc.lacks {
							lacks = hint.Revision
						}
						if step.status == "todo" {
							todo = hint
						}
						if i < tc.taken {
							h.deliver(hint)
							h.admit()
						}
					}
					before := h.issue()
					board := probeLogBoard{h.served, lacks}
					h.w.dispatch, h.queue.client = board, board
					switch order {
					case "event":
						h.deliver(todo)
						h.admit()
					case "listed":
						h.list(false)
						h.admit()
					case "restarted":
						h.restartOn(board)
						h.admit()
					}
					got := h.end()
					t.Errorf("PROBE|%s|%s|bound %t|%s|start %q|phase %s>%s|gen %d>%d|status %s|readmitted %d|closed %t|stopped %q|slot %t|cursor %d|failing %.90q|END", tc.name, order, bound,
						got.Ends, got.Start, before.Phase, got.Phase, before.Generation, got.Generation, got.Status, got.ReadmittedSeq, got.ClosedOnChecks, got.StoppedBy, got.Slotted, got.Cursor, got.Failing)
				})
			}
		}
	}
}

type probeLogBoard struct {
	*historyBoard
	lacks int64
}

func (b probeLogBoard) without(events []json.RawMessage) []json.RawMessage {
	return slices.DeleteFunc(slices.Clone(events), func(raw json.RawMessage) bool {
		var event struct {
			Seq int64 `json:"seq"`
		}
		return json.Unmarshal(raw, &event) == nil && event.Seq == b.lacks
	})
}

func (b probeLogBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := b.historyBoard.EventsPage(ctx, key, after)
	if key == xpRoot {
		page.Events = b.without(page.Events)
	}
	return page, err
}

func (b probeLogBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	events, err := b.historyBoard.EventsAfter(ctx, key, after)
	if key == xpRoot {
		events = b.without(events)
	}
	return events, err
}
