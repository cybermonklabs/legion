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
	unasked := rootStep{status: "todo", session: dispatch.DaemonSession(xpRoot)}
	link := rootEdit{field: "parent", after: liveParent}
	plain := rootEdit{field: "title", before: liveParent, after: liveParent}
	bound := rootEdit{field: "title", before: liveParent, after: liveParent, bound: true}
	rows := map[string][]rootStep{
		"stop asked": {stopFromAbove, askedTodo}, "stop asked edit": {stopFromAbove, askedTodo, editRoot},
		"stop asked park asked": {stopFromAbove, askedTodo, parkRoot, askedTodo}, "stop unasked": {stopFromAbove, unasked},
		"close asked": {otherClose, askedTodo}, "close stop asked": {otherClose, stopFromAbove, askedTodo},
		"proof asked": {verifiedClose, askedTodo}, "proof todo stop asked": {verifiedClose, todoRoot, stopFromAbove, askedTodo},
		"proof session stop asked": {verifiedClose, sessionTodo, stopFromAbove, askedTodo}, "proof stop asked": {verifiedClose, stopFromAbove, askedTodo},
		"park asked": {parkRoot, askedTodo}, "asked": {askedTodo},
	}
	for kind, edit := range map[string]rootEdit{"linked": plain, "bound": bound, "own": link} {
		for _, hidden := range []string{"edit", "proof"} {
			for name, steps := range rows {
				for _, order := range []string{"events", "last event", "last two events", "last listing", "only listing", "restart", "late"} {
					if hidden == "proof" && name != "asked" && name != "stop asked" {
						continue
					}
					t.Run(fmt.Sprintf("%s %s %s %s", kind, hidden, name, order), func(t *testing.T) {
						t.Parallel()
						h := newHistoryRig(t, edit)
						gap := editRoot
						if hidden == "proof" {
							gap = verifiedClose
						}
						board := zzGapBoard{h.served, h.store(gap).Revision}
						h.w.dispatch, h.queue.client = board, board
						var late []intake.IssueHint
						for i, step := range steps {
							hint := h.store(step)
							last := i == len(steps)-1
							switch {
							case order == "late":
								late = append([]intake.IssueHint{hint}, late...)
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
						h.deliver(late...)
						h.admit()
						h.list(false)
						h.admit()
						got, root := h.end(), h.issue()
						t.Errorf("ZZV %s %s|%s|%s| ends %s restarted %t stopped %q at %d", kind, hidden, name, order, got.Ends, root.ReadmittedSeq > 0, root.StoppedBy, root.StopSeq)
					})
				}
			}
		}
	}
}
