package daemon

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestProbeDeepAnAncestorsHoldALostTodoAndALaterStop(t *testing.T) {
	t.Parallel()
	sessionTodo := rootStep{status: "todo", session: "ses_other"}
	for _, linked := range []bool{false, true} {
		for name, later := range map[string][]rootStep{
			"no later stop":                      nil,
			"label removed, label set":           {{unlabels: true}, {labels: true}},
			"a person's park, a session's todo":  {parkRoot, sessionTodo},
			"label removed, set, session's todo": {{unlabels: true}, {labels: true}, sessionTodo},
		} {
			for _, holder := range []string{"an ancestor", "the root itself"} {
				t.Run(fmt.Sprintf("%v/%s/%s", linked, name, holder), func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, linkUnderALiveTree)
					if linked {
						h.deliver(h.store(editRoot))
						h.admit()
					}
					if holder == "an ancestor" {
						h.deliver(h.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": liveParent, "by_seq": 1, "cause": "backlog"}))
					} else {
						h.deliver(h.store(parkRoot))
					}
					h.admit()
					held := h.end()
					lost := h.store(todoRoot)
					for _, step := range later {
						h.deliver(h.store(step))
						h.admit()
					}
					say("D2|before the listing|linked=%v|%s holds|todo lost at %d, then %s|held %s stop_seq=%d|%+v", linked, holder, lost.Revision, name, held.StoppedBy, held.StopSeq, h.end())
					h.list(false)
					h.admit()
					h.deliver()
					h.admit()
					say("D2|after a listing|linked=%v|%s holds|todo lost at %d, then %s|dispatch=%s labeled=%v|%+v", linked, holder, lost.Revision, name, h.status, h.labeled, h.end())
				})
			}
		}
	}
}

func TestProbeDeepAClosedListingAndARootUnlinkedBefore(t *testing.T) {
	t.Parallel()
	for _, below := range []string{"LEGION-530", "LEGION-580"} {
		for name, steps := range map[string][]rootStep{
			"label removed, a person's close": {{unlabels: true}, otherClose},
			"label removed, a park":           {{unlabels: true}, parkRoot},
			"label removed":                   {{unlabels: true}},
			"a person's close":                {otherClose},
		} {
			for _, listed := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/%v", below, name, listed), func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, renameOfAFreeRoot)
					parent := xpRoot
					putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: below, Tree: below, Parent: &parent, Project: "LEGION", Title: below, Repo: gcRepo,
						DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
						Rank: "Z", LastDispatchSeq: 1, HandedOver: true})
					gcClaim(t, h.pool, below, below)
					if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), h.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", below) }); err != nil {
						t.Fatal(err)
					}
					h.board.put(below, "in_progress", xpRoot, true)
					h.board.mu.Lock()
					h.board.issues[below].parent = ""
					h.board.mu.Unlock()
					h.board.store(below, "issue.updated", gcPerson, map[string]any{"key": below, "title": below, "rank": "Z", "resolved_repo": gcRepo,
						"status": "in_progress", "labels": []string{dispatch.LegionLabel}, "changed": []string{"parent"}, "parent": nil})
					hints := h.storeAll(steps)
					if !listed {
						h.deliver(hints...)
					}
					for pass := 1; pass <= 2; pass++ {
						h.list(false)
						h.admit()
					}
					got := readIssue(t, h.pool, below)
					tree := &gcRig{t: t, pool: h.pool, queue: h.queue}
					say("D5|unlinked root %s|above: %s|only listings=%v|phase=%s status=%s stopped_by=%q parent=%q ends=%d|root %s|%v %v", below, name, listed, got.Phase, got.Status, got.StoppedBy,
						intake.ParentKey(got.Parent), tree.sessionEnds(below, 0), h.end().Ends, h.failing, h.broken)
				})
			}
		}
	}
}

type probeLogBoard struct {
	*historyBoard
	silent atomic.Bool
}

func (b *probeLogBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if b.silent.Load() {
		return dispatch.EventPage{}, fmt.Errorf("the log cannot be read")
	}
	return b.historyBoard.EventsPage(ctx, key, after)
}

func TestProbeDeepACloseWhoseLogCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, step := range map[string]rootStep{"a person's close": otherClose, "a verified close": verifiedClose, "a park": parkRoot} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			board := &probeLogBoard{historyBoard: h.served}
			h.w.dispatch, h.queue.client = board, board
			h.store(step)
			board.silent.Store(true)
			for pass := 1; pass <= 3; pass++ {
				h.list(false)
				h.admit()
				say("D6|%s|log silent, listing %d|%+v", name, pass, h.end())
			}
			board.silent.Store(false)
			h.queue.retry(t.Context())
			h.settle()
			h.admit()
			say("D6|%s|log back, the retry only|%+v", name, h.end())
			h.broken = nil
			h.list(false)
			h.admit()
			say("D6|%s|log back, one more listing|%+v", name, h.end())
		})
	}
}

type probeSnapshotBoard struct {
	*historyBoard
	fired atomic.Bool
	newer func()
}

func (b *probeSnapshotBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.historyBoard.WorkflowSnapshot(ctx, key)
	if key == xpRoot && b.newer != nil && b.fired.CompareAndSwap(false, true) {
		b.newer()
	}
	return snapshot, err
}

func TestProbeDeepAnOldListingAndANewerLink(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, linkUnderALiveTree)
	recordOutboxWrites(t, h.pool)
	board := &probeSnapshotBoard{historyBoard: h.served}
	h.w.dispatch, h.queue.client = board, board
	h.store(editRoot)
	show := func(when string) {
		got := h.issue()
		say("D7|fired=%v|%s|dispatch parent=%q recorded parent=%q told=%q reparent reads=%d cursor=%d %v", board.fired.Load(), when, h.parent, intake.ParentKey(got.Parent), got.ToldParent,
			outboxWrites(t, h.pool, xpRoot, record.OutboxKindReparentSeed), got.LastDispatchSeq, h.broken)
	}
	show("before")
	board.newer = func() {
		h.edit = rootEdit{field: "parent", after: idleParent}
		h.deliver(h.store(editRoot))
		show("after the newer link's own event")
	}
	h.list(false)
	show("after the older listing")
	for pass := 1; pass <= 2; pass++ {
		h.list(false)
		h.admit()
		show(fmt.Sprintf("after newer listing %d", pass))
	}
}

func TestProbeDeepTheControllersTodoAfterAVerifiedClose(t *testing.T) {
	t.Parallel()
	for name, before := range map[string][]rootStep{
		"done to todo": nil, "a person's in_progress first": {{status: "in_progress"}}, "a session's in_progress first": {begunBySome},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, late := range []bool{false, true} {
				h := newHistoryRig(t, renameOfAFreeRoot)
				h.deliver(h.store(verifiedClose))
				h.admit()
				hints := h.storeAll(before)
				changed := []string{"status"}
				if len(before) == 0 {
					changed = append(changed, "closed_at")
				}
				h.status = "todo"
				h.board.setStatus(xpRoot, "todo")
				hint := h.board.store(xpRoot, "issue.updated", dispatch.Actor{Kind: "session", ID: "ses_controller"}, map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y",
					"resolved_repo": gcRepo, "status": "todo", "status_role": "controller", "labels": []string{dispatch.LegionLabel}, "changed": changed, "closed_at": nil, "parent": nil})
				hint.Lifecycle = true
				if late {
					h.list(false)
					h.admit()
				}
				h.deliver(append(hints, hint)...)
				h.admit()
				h.list(false)
				h.admit()
				say("D1|the controller's todo after a verified close|%s|after a listing=%v|%+v", name, late, h.end())
			}
		})
	}
}
