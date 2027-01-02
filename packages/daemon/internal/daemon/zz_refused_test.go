package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

type zzRefusedBoard struct{ *historyBoard }

func (b zzRefusedBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if key == xpRoot {
		return dispatch.EventPage{}, &dispatch.Error{Status: http.StatusForbidden, Message: "the event range is refused"}
	}
	return b.historyBoard.EventsPage(ctx, key, after)
}

func (b zzRefusedBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, key, after)
	return page.Events, err
}

func TestZZUnreadLinkRefused(t *testing.T) {
	t.Parallel()
	edits := map[string]rootEdit{
		"own":    {field: "parent", after: liveParent},
		"linked": {field: "title", before: liveParent, after: liveParent},
		"bound":  {field: "title", before: liveParent, after: liveParent, bound: true},
		"free":   {field: "title"},
	}
	stops := map[string][]rootStep{"park": {parkRoot}, "session park": {sessionPark}, "label off": {unlabelled}, "close": {otherClose}, "proven close": {provenClose}, "stop from above": {stopFromAbove}, "none": {}}
	for name, edit := range edits {
		for stopped, steps := range stops {
			if stopped == "stop from above" && name == "free" {
				continue
			}
			for _, edited := range []string{"delivered", "unread"} {
				for _, way := range []string{"delivered", "listed", "restart"} {
					for who, todo := range map[string]rootStep{"person": todoRoot, "asked": askedTodo} {
						for _, shown := range []string{"delivered", "listed", "restart"} {
							form := "refused|" + name + " edit " + edited + "|" + stopped + " " + way + "|" + who + " todo " + shown
							t.Run(form, func(t *testing.T) {
								t.Parallel()
								h := newHistoryRig(t, edit)
								h.deliver(h.store(begunByPerson))
								h.admit()
								board := zzRefusedBoard{h.served}
								h.w.dispatch, h.queue.client = board, board
								take := func(hint intake.IssueHint, way string) {
									switch way {
									case "delivered":
										h.deliver(hint)
									case "listed":
										h.list(false)
									case "restart":
										h.restartOn(board)
									}
									h.admit()
								}
								take(h.store(editRoot), edited)
								for _, step := range steps {
									take(h.store(step), way)
								}
								at := h.end().Ends
								for range 2 {
									h.list(false)
									h.admit()
								}
								settled := h.end().Ends
								if stopped == "label off" {
									h.store(relabelled)
								}
								take(h.store(todo), shown)
								for range 2 {
									h.list(false)
									h.admit()
								}
								end := h.end()
								got := h.issue()
								t.Logf("ZZF %s|%s|stop %s then %s, todo %s gen=%d readmitted=%d stopped=%q at %d cursor=%d parent=%q proof=%t slot=%t start=%q|failing=%s", os.Getenv("ZZ_SIDE"), form, at, settled, end.Ends,
									got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, intake.ParentKey(got.Parent), got.ClosedOnChecksAt != nil, end.Slotted, end.Start, end.Failing)
							})
						}
					}
				}
			}
		}
	}
}
