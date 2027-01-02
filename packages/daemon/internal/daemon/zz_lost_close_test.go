package daemon

import (
	"context"
	"encoding/json"
	"os"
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

func zzLine(t *testing.T, form string, h *historyRig, end rootEnd) {
	t.Helper()
	got := h.issue()
	t.Logf("ZZF %s|%s|%s gen=%d readmitted=%d stopped=%q at %d cursor=%d parent=%q proof=%t kept=%d carried=%d slot=%t start=%q|failing=%s", os.Getenv("ZZ_SIDE"), form, end.Ends,
		got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, intake.ParentKey(got.Parent), got.ClosedOnChecksAt != nil, end.Kept, end.Carried, end.Slotted, end.Start, end.Failing)
}

func TestZZUnreadLinkHistories(t *testing.T) {
	t.Parallel()
	forms := []string{"known park, edit, todo, a person's close, a session's todo", "close, failed check, todo, close, failed check, edit, park",
		"close, failed check, todo, close, failed check, edit, todo", "known close, failed check, todo, close, failed check, edit, todo"}
	for _, history := range rootHistories {
		if !slices.Contains(forms, history.name) {
			continue
		}
		for order := range readOrders {
			for _, log := range []bool{false, true} {
				from := "state"
				if log {
					from = "log"
				}
				t.Run(history.name+" "+order+" "+from, func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, renameOfAFreeRoot)
					h.served.omitLifecycle = log
					zzLine(t, "history|"+history.name+"|"+order+"|"+from, h, h.endOf(history, order))
				})
			}
		}
	}
}

func TestZZUnreadLinkLostClose(t *testing.T) {
	t.Parallel()
	edits := map[string]rootEdit{
		"own linked before the close": {field: "parent", after: liveParent},
		"linked from the start":       {field: "title", before: liveParent, after: liveParent},
		"bound from the start":        {field: "title", before: liveParent, after: liveParent, bound: true},
		"free":                        {field: "title"},
		"moved":                       {field: "parent", before: idleParent, after: liveParent},
		"unlinked":                    {field: "parent", before: liveParent},
	}
	for name, edit := range edits {
		for _, begun := range []bool{false, true} {
			for _, linked := range []string{"delivered", "listed", "unread"} {
				for _, closed := range []string{"delivered", "listed"} {
					for who, todo := range map[string]rootStep{"person": todoRoot, "asked": askedTodo} {
						for _, shown := range []string{"delivered", "listed"} {
							began := "never begun"
							if begun {
								began = "begun"
							}
							form := "lost close|" + name + " " + linked + ", " + began + ", close " + closed + "|" + who + " todo " + shown
							t.Run(form, func(t *testing.T) {
								t.Parallel()
								h := newHistoryRig(t, edit)
								take := func(hint intake.IssueHint, way string) {
									switch way {
									case "delivered":
										h.deliver(hint)
									case "listed":
										h.list(false)
									}
									h.admit()
								}
								if begun {
									take(h.store(begunByPerson), "delivered")
								}
								take(h.store(editRoot), linked)
								lost := h.store(provenClose)
								take(lost, closed)
								board := zzGapBoard{h.served, lost.Revision}
								h.w.dispatch, h.queue.client = board, board
								take(h.store(todo), shown)
								for range 2 {
									h.list(false)
									h.admit()
								}
								zzLine(t, form, h, h.end())
							})
						}
					}
				}
			}
		}
	}
}
