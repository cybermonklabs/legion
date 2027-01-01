package daemon

import (
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"os"
	"slices"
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

func TestZZUnreadLinkAtTodo(t *testing.T) {
	t.Parallel()
	side := os.Getenv("ZZ_SIDE")
	kinds := []rootEdit{
		{name: "free", field: "title"},
		{name: "linked behind the gap", field: "parent", after: liveParent},
		{name: "linked from the start", field: "title", before: liveParent, after: liveParent},
		{name: "moved behind the gap", field: "parent", before: idleParent, after: liveParent},
		{name: "unlinked behind the gap", field: "parent", before: liveParent},
		{name: "bound from the start", field: "title", before: liveParent, after: liveParent, bound: true},
	}
	todos := map[string]rootStep{"a person's todo": todoRoot, "a session's todo": sessionTodo}
	for _, edit := range kinds {
		for _, began := range []string{"closed behind the gap", "the close is the gap", "closed before the gap"} {
			for who, todo := range todos {
				for _, way := range []string{"delivered", "by a listing"} {
					t.Run(edit.name+" "+began+" "+who+" "+way, func(t *testing.T) {
						t.Parallel()
						h := newHistoryRig(t, edit)
						h.served.omitLifecycle = false
						for _, step := range []rootStep{parkRoot, todoRoot} {
							h.deliver(h.store(step))
							h.admit()
						}
						if began == "closed before the gap" {
							h.deliver(h.store(zzProven))
							h.admit()
						}
						var hints []intake.IssueHint
						lost := h.store(map[bool]rootStep{true: zzProven, false: {}}[began == "the close is the gap"])
						h.w.dispatch, h.queue.client = zzGapBoard{h.served, lost.Revision}, zzGapBoard{h.served, lost.Revision}
						hints = append(hints, h.store(editRoot))
						if began == "closed behind the gap" {
							hints = append(hints, h.store(zzProven))
						}
						hints = append(hints, h.store(todo))
						if way == "delivered" {
							h.deliver(hints...)
						}
						for range 3 {
							h.list(false)
							h.admit()
						}
						h.deliver()
						zzReport(t, h, side, edit.name, began, who, way)
					})
				}
			}
		}
		for _, then := range []string{"nothing", "a park"} {
			for _, way := range []string{"delivered", "by a listing"} {
				t.Run(edit.name+" waits for its first slot "+then+" "+way, func(t *testing.T) {
					t.Parallel()
					h := historyRigOf(t, edit, xpShape{unrecorded: true})
					h.served.omitLifecycle = false
					zzFillsTheLine(h)
					h.deliver(h.store(todoRoot))
					h.list(false)
					h.admit()
					if h.slotted() {
						t.Fatal("premise: the root has a slot before the gap")
					}
					recorded := h.issue().LastDispatchSeq
					lost := h.store(rootStep{})
					h.w.dispatch, h.queue.client = zzGapBoard{h.served, lost.Revision}, zzGapBoard{h.served, lost.Revision}
					hints := []intake.IssueHint{h.store(editRoot)}
					if then == "a park" {
						hints = append(hints, h.store(parkRoot))
					}
					if way == "delivered" {
						h.deliver(hints...)
					}
					for range 2 {
						h.list(false)
						h.admit()
					}
					full := h.slotted()
					h.board.setStatus(zzHolder, "backlog")
					h.deliver(h.board.store(zzHolder, "issue.updated", gcPerson, map[string]any{"key": zzHolder, "title": zzHolder, "status": "backlog", "rank": "A",
						"resolved_repo": gcRepo, "labels": []string{dispatch.LegionLabel}, "changed": []string{"status"}, "parent": nil}))
					h.admit()
					for range 2 {
						h.list(false)
						h.admit()
					}
					h.deliver()
					zzReport(t, h, side, edit.name, fmt.Sprintf("waits at %d, slot while full %t", recorded, full), then, way)
				})
			}
		}
	}
}

func zzReport(t *testing.T, h *historyRig, side, name, began, what, way string) {
	t.Helper()
	got := h.issue()
	stopped := got.StoppedBy
	if stopped == "" && got.Status == "done" {
		stopped = "closed"
	}
	end := h.end()
	fail := end.Failing
	if len(fail) > 170 {
		fail = fail[:170]
	}
	t.Logf("ZZF %s|%s|%s|%s|%s|%q then %s gen=%d stopped=%q at %d cursor=%d parent after=%q start=%q slot=%t|failing=%s", side, name, began, what, way, stopped, end.Ends,
		got.Generation, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, intake.ParentKey(got.Parent), end.Start, h.slotted(), fail)
}

const zzHolder = "LEGION-543"

var zzProven = rootStep{status: record.DoneStatus, closes: true, session: dispatch.DaemonSession(xpRoot)}

func zzFillsTheLine(h *historyRig) {
	h.t.Helper()
	putOutboxIssue(h.t, h.pool, record.NewStore(), record.Issue{Key: zzHolder, Tree: zzHolder, Project: "LEGION", Title: zzHolder, Repo: gcRepo,
		DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", LastDispatchSeq: 1, HandedOver: true})
	h.exec(`insert into slots (issue, index, admitted_at) values ($1, 0, now())`, zzHolder)
	if err := store.Transact(pg.InClass(h.t.Context(), pg.ClassFacts), h.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", zzHolder) }); err != nil {
		h.t.Fatal(err)
	}
	h.board.put(zzHolder, "in_progress", "", true)
}
