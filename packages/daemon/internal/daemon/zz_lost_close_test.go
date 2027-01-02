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

func TestZZUnreadLinkEveryHistory(t *testing.T) {
	t.Parallel()
	for _, history := range rootHistories {
		for order := range readOrders {
			for _, log := range []bool{false} {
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
