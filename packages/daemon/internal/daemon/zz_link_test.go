package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync/atomic"
	"testing"

	"context"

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

func TestZZUnreadLink(t *testing.T) {
	t.Parallel()
	side := os.Getenv("ZZ_SIDE")
	kinds := []rootEdit{
		{name: "unlinked behind the gap", field: "parent", before: liveParent},
		{name: "unlinked from an idle parent behind the gap", field: "parent", before: idleParent},
		{name: "moved behind the gap", field: "parent", before: liveParent, after: idleParent},
		{name: "moved to a live parent behind the gap", field: "parent", before: idleParent, after: liveParent},
		{name: "linked to an idle parent behind the gap", field: "parent", after: idleParent},
		{name: "bound from the start", field: "title", before: liveParent, after: liveParent, bound: true},
		{name: "bound behind the gap", field: "parent", after: liveParent, binds: true},
	}
	stops := map[string]rootStep{"park": parkRoot, "stop from above": stopFromAbove, "close": otherClose}
	for _, edit := range kinds {
		for _, began := range []string{"park and todo", "runs", "stands at todo"} {
			for _, link := range []string{"link delivered", "link by a listing", "link delivered and listed"} {
				for what, stop := range stops {
					for _, way := range []string{"delivered", "by a listing"} {
						t.Run(edit.name+" "+began+" "+link+" "+what+" "+way, func(t *testing.T) {
							t.Parallel()
							h := newHistoryRig(t, edit)
							h.served.omitLifecycle = false
							if began != "runs" {
								h.deliver(h.store(parkRoot))
								h.admit()
								h.deliver(h.store(todoRoot))
								h.admit()
							}
							if began != "stands at todo" {
								h.deliver(h.store(begunBySome))
								h.admit()
							}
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
							parent := intake.ParentKey(h.issue().Parent)
							hint := h.store(stop)
							if way == "delivered" {
								h.deliver(hint)
							} else {
								h.list(false)
							}
							h.admit()
							for range 2 {
								h.list(false)
								h.admit()
							}
							stopped := h.issue().StoppedBy
							if stopped == "" && h.issue().Status == "done" {
								stopped = "closed"
							}
							h.deliver(h.store(todoRoot))
							h.admit()
							for range 2 {
								h.list(false)
								h.admit()
							}
							h.deliver()
							got := h.issue()
							end := h.end()
							fail := end.Failing
							if len(fail) > 170 {
								fail = fail[:170]
							}
							t.Logf("ZZF %s|%s|%s, %s|%s|%s|%q then %s gen=%d stopped=%q at %d cursor=%d parent before=%q after=%q slot=%t|failing=%s", side, edit.name, began, link, what, way, stopped, end.Ends,
								got.Generation, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, parent, intake.ParentKey(got.Parent), h.slotted(), fail)
						})
					}
				}
			}
		}
	}
}

type zzFailsOnce struct {
	*historyBoard
	reads, fails atomic.Int64
}

func (b *zzFailsOnce) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if key == xpRoot && b.reads.Add(1) == b.fails.Load() {
		return dispatch.EventPage{}, &dispatch.TransientError{Err: errors.New("no answer")}
	}
	return b.historyBoard.EventsPage(ctx, key, after)
}

func TestZZUnreadLinkFailedRead(t *testing.T) {
	t.Parallel()
	for _, omit := range []bool{false, true} {
		for fails := range int64(9) {
			for _, missed := range []bool{false, true} {
				t.Run(fmt.Sprintf("omit %t fails %d missed todo %t", omit, fails, missed), func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, rootEdit{name: "link", field: "parent", after: liveParent})
					h.served.omitLifecycle = omit
					if missed {
						h.deliver(h.store(parkRoot))
						h.admit()
						h.store(todoRoot)
					} else {
						h.deliver(h.store(begunBySome))
						h.store(rootStep{})
					}
					link := h.store(editRoot)
					board := &zzFailsOnce{historyBoard: h.served}
					board.fails.Store(fails)
					h.w.dispatch, h.queue.client = board, board
					h.deliver(link)
					h.admit()
					got := h.issue()
					t.Logf("ZZR omit %t|missed %t|fails %d of %d|cursor=%d readmitted=%d stopped=%q parent=%q failing=%v", omit, missed, fails, board.reads.Load(), got.LastDispatchSeq, got.ReadmittedSeq, got.StoppedBy, intake.ParentKey(got.Parent), h.failing)
				})
			}
		}
	}
}

func TestZZUnreadLinkForms(t *testing.T) {
	t.Parallel()
	side := os.Getenv("ZZ_SIDE")
	kinds := []struct {
		rootEdit
		first  *rootEdit
		moving bool
	}{
		{rootEdit: rootEdit{name: "linked with a move", field: "parent", after: liveParent}, moving: true},
		{rootEdit: rootEdit{name: "linked to an idle parent with a move", field: "parent", after: idleParent}, moving: true},
		{rootEdit: rootEdit{name: "unlinked with a move", field: "parent", before: liveParent}, moving: true},
		{rootEdit: rootEdit{name: "linked twice", field: "parent", after: liveParent}, first: &rootEdit{field: "parent", after: idleParent}},
		{rootEdit: rootEdit{name: "linked and unlinked", field: "parent"}, first: &rootEdit{field: "parent", after: liveParent}},
		{rootEdit: rootEdit{name: "unlinked and linked", field: "parent", before: idleParent, after: liveParent}, first: &rootEdit{field: "parent"}},
	}
	stops := map[string]rootStep{"park": parkRoot, "stop from above": stopFromAbove, "close": otherClose}
	for _, edit := range kinds {
		for _, began := range []string{"park and todo", "runs", "stands at todo"} {
			for _, link := range []string{"link delivered", "link by a listing", "link delivered and listed"} {
				for what, stop := range stops {
					for _, way := range []string{"delivered", "by a listing"} {
						t.Run(edit.name+" "+began+" "+link+" "+what+" "+way, func(t *testing.T) {
							t.Parallel()
							h := newHistoryRig(t, edit.rootEdit)
							h.served.omitLifecycle = false
							if began != "runs" {
								h.deliver(h.store(parkRoot))
								h.admit()
								h.deliver(h.store(todoRoot))
								h.admit()
							}
							if began != "stands at todo" {
								h.deliver(h.store(begunBySome))
								h.admit()
							}
							lost := h.store(rootStep{})
							var linked []intake.IssueHint
							if edit.first != nil {
								h.edit = *edit.first
								linked = append(linked, h.store(editRoot))
								h.edit = edit.rootEdit
							}
							step := editRoot
							if edit.moving {
								step = rootStep{edits: true, status: map[bool]string{true: "in_progress", false: "testing"}[began == "stands at todo"], session: "ses_other"}
							}
							linked = append(linked, h.store(step))
							board := zzGapBoard{h.served, lost.Revision}
							h.w.dispatch, h.queue.client = board, board
							if link != "link by a listing" {
								h.deliver(linked...)
							}
							if link != "link delivered" {
								h.list(false)
							}
							h.admit()
							parent := intake.ParentKey(h.issue().Parent)
							hint := h.store(stop)
							if way == "delivered" {
								h.deliver(hint)
							} else {
								h.list(false)
							}
							h.admit()
							for range 2 {
								h.list(false)
								h.admit()
							}
							stopped := h.issue().StoppedBy
							if stopped == "" && h.issue().Status == "done" {
								stopped = "closed"
							}
							h.deliver(h.store(todoRoot))
							h.admit()
							for range 2 {
								h.list(false)
								h.admit()
							}
							h.deliver()
							got := h.issue()
							end := h.end()
							fail := end.Failing
							if len(fail) > 170 {
								fail = fail[:170]
							}
							t.Logf("ZZF %s|%s|%s, %s|%s|%s|%q then %s gen=%d stopped=%q at %d cursor=%d parent before=%q after=%q slot=%t|failing=%s", side, edit.name, began, link, what, way, stopped, end.Ends,
								got.Generation, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, parent, intake.ParentKey(got.Parent), h.slotted(), fail)
						})
					}
				}
			}
		}
	}
}
