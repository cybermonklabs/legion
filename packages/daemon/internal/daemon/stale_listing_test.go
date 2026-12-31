package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAStartNamesARootThatNothingStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		steps   []rootStep
		strands bool
		lines   int
	}{
		{"left with no stop and no run", []rootStep{parkRoot}, true, 1},
		{"stopped, with a todo still to take", []rootStep{parkRoot}, false, 0},
		{"running", nil, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			h := newHistoryRig(t, renameOfAFreeRoot)
			h.w.log = slog.New(slog.NewTextHandler(&logged, nil))
			for _, step := range tc.steps {
				h.deliver(h.store(step))
			}
			todo := h.store(todoRoot)
			if tc.strands {
				h.exec(`update issues set stopped_by = '', stop_seq = 0, dispatch_status = 'todo', last_dispatch_seq = $2 where key = $1`, xpRoot, todo.Revision)
			}
			h.restart()
			h.list(false)
			if got := strings.Count(logged.String(), "it stands with no stop and no run"); got != tc.lines {
				t.Errorf("a start and a later listing name the root %d times, want %d: %+v", got, tc.lines, h.end())
			}
			if stands := h.end(); tc.strands && (stands.Ends != "stopped" || stands.Generation != 1) {
				t.Errorf("the root the line names ends at %+v, want it left as it stands", stands)
			}
		})
	}
}

type overtakenBoard struct {
	*historyBoard
	overtaken atomic.Bool
	newer     func()
}

func (b *overtakenBoard) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	children, err := b.historyBoard.ListChildren(ctx, parent)
	if parent == xpRoot && b.overtaken.CompareAndSwap(false, true) {
		b.newer()
	}
	return children, err
}

type overtakenSnapshotBoard struct{ *overtakenBoard }

func (b overtakenSnapshotBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.overtakenBoard.WorkflowSnapshot(ctx, key)
	if key == xpRoot && b.overtaken.CompareAndSwap(false, true) {
		b.newer()
	}
	return snapshot, err
}

func TestAListingOvertakenByANewerLinkLeavesThatLink(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, linkUnderALiveTree)
	recordOutboxWrites(t, h.pool)
	board := &overtakenBoard{historyBoard: h.served}
	board.newer = func() {
		h.edit = rootEdit{field: "parent", after: idleParent}
		h.deliver(h.store(editRoot))
	}
	h.w.dispatch, h.queue.client = board, overtakenSnapshotBoard{board}
	h.store(editRoot)
	h.list(false)
	if !board.overtaken.Load() {
		t.Fatal("premise: the listing read no workflow of the root, so no event came between")
	}
	told := outboxWrites(t, h.pool, xpRoot, record.OutboxKindReparentSeed)
	if got := h.issue(); intake.ParentKey(got.Parent) != idleParent || got.ToldParent != "" || told != 0 {
		t.Fatalf("the older listing leaves the root under %q, told of %q with %d notices, want it under %s and no notice of its older parent",
			intake.ParentKey(got.Parent), got.ToldParent, told, idleParent)
	}
}

func TestAStopFromAListingLeavesTheRunOfATodoTakenMeanwhile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		shown, newer []rootStep
	}{
		{"a backlog", []rootStep{parkRoot}, []rootStep{todoRoot}},
		{"the label gone", []rootStep{unlabelled}, []rootStep{relabelled, parkRoot, todoRoot}},
		{"the label gone and a close", []rootStep{unlabelled, otherClose}, []rootStep{relabelled, parkRoot, todoRoot}},
	} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, {name: "a rename of a linked root", before: liveParent, after: liveParent}} {
			t.Run(tc.name+", "+edit.name, func(t *testing.T) {
				t.Parallel()
				end := func(listed bool) rootEnd {
					h := newHistoryRig(t, edit)
					hints := h.storeAll(tc.shown)
					overtaken := !listed
					newer := func() {
						overtaken = true
						h.deliver(append(hints, h.storeAll(tc.newer)...)...)
					}
					if listed {
						board := &overtakenBoard{historyBoard: h.served, newer: newer}
						h.w.dispatch = board
						h.list(false)
						h.w.dispatch = h.served
					} else {
						newer()
					}
					if !overtaken {
						t.Fatal("premise: the listing read no children of the root, so no event came between")
					}
					for range 2 {
						h.admit()
						h.list(false)
					}
					return h.end()
				}
				want := end(false)
				if want.Ends != "runs" || want.Failing != "" {
					t.Fatalf("control: the delivered events leave %+v, want the root to run", want)
				}
				if got := end(true); got != want {
					t.Errorf("events taken while a listing is read leave\n%+v\nwant, as without the listing,\n%+v", got, want)
				}
			})
		}
	}
}
