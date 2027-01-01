package daemon

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestASnapshotParkKeepsTheHistoryOfARootWithAPlainParentLink(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, rootEdit{field: "title", before: liveParent, after: liveParent})
	park := h.store(parkRoot)
	local := h.issue()
	var taken intake.DispatchIssue
	h.queue.lifecycleHandlers = append(h.queue.lifecycleHandlers, taskLifecycleFactWrite(
		func(_ context.Context, _ pgx.Tx, fact intake.Fact) error {
			if issue, ok := fact.(intake.DispatchIssue); ok && issue.Seq == park.Revision {
				taken = issue
			}
			return nil
		}))
	h.recoverStoredLifecycle()
	if got := h.issue(); got.StoppedBy != xpRoot || got.StopSeq != park.Revision {
		t.Fatalf("the park at %d left the linked root stopped by %q at %d", park.Revision, got.StoppedBy, got.StopSeq)
	}
	if taken.TaskBound || taken.TaskRootHistory == nil || taken.TaskRootHistory.After != local.LastDispatchSeq ||
		taken.TaskRootHistory.Through != park.Revision {
		t.Fatalf("the park was applied with a task binding %t and root history %+v", taken.TaskBound, taken.TaskRootHistory)
	}
}

func TestAClosedSnapshotTakesOnlyItsRootsLabelRemoval(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, renameOfAFreeRoot)
	h.store(stopFromAbove)
	h.store(otherClose)
	remove := h.store(unlabelled)
	h.recoverStoredLifecycle()
	if got := h.issue(); got.StoppedBy != xpRoot || got.StopSeq != remove.Revision {
		t.Fatalf("closed at Dispatch, the root is held by %q at %d, want only its label removal at %d", got.StoppedBy, got.StopSeq, remove.Revision)
	}
}

func TestASnapshotStopNoticeRequiresItsRootsLabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, by string
		removes  bool
	}{
		{name: "labeled", by: liveParent},
		{name: "unlabeled", by: xpRoot, removes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			stop := h.store(stopFromAbove)
			if tc.removes {
				stop = h.store(unlabelled)
			}
			h.recoverStoredLifecycle()
			if got := h.issue(); got.StoppedBy != tc.by || got.StopSeq != stop.Revision {
				t.Fatalf("the root is held by %q at %d, want %q at %d", got.StoppedBy, got.StopSeq, tc.by, stop.Revision)
			}
		})
	}
}

func (h *historyRig) recoverStoredLifecycle() {
	h.t.Helper()
	h.served.omitLifecycle = false
	ctx := h.t.Context()
	snapshot, err := h.served.WorkflowSnapshot(ctx, xpRoot)
	if err != nil {
		h.t.Fatal(err)
	}
	if snapshot.Lifecycle == nil || snapshot.Lifecycle.Last == nil {
		h.t.Fatal("the fixture did not project a stop into the workflow snapshot")
	}
	local := h.issue()
	if err := h.queue.recoverSnapshotLifecycle(ctx, snapshot, snapshot.Revision, 0, &local, &missedStopScan{}); err != nil {
		h.t.Fatal(err)
	}
}

func TestAFreeRootTakesAParkAndATodoBehindAnEventThatDispatchCannotReturn(t *testing.T) {
	t.Parallel()
	lost := func(h *historyRig, hint intake.IssueHint) {
		h.served.mu.Lock()
		defer h.served.mu.Unlock()
		delete(h.served.events, gcEventKey{issue: xpRoot, id: hint.Event})
	}
	h := newHistoryRig(t, renameOfAFreeRoot)
	h.served.omitLifecycle = false
	lost(h, h.store(editRoot))
	park := h.store(parkRoot)
	h.list(false)
	h.list(false)
	if got := h.issue(); got.StoppedBy != xpRoot || got.StopSeq != park.Revision || h.slotted() {
		t.Fatalf("a person parked the root at %d behind the lost event: stopped by %q at %d, slotted %t", park.Revision, got.StoppedBy, got.StopSeq, h.slotted())
	}
	lost(h, h.store(editRoot))
	todo := h.store(todoRoot)
	h.deliver(h.store(editRoot))
	h.admit()
	if got := h.issue(); got.StoppedBy != "" || got.ReadmittedSeq != todo.Revision || !h.slotted() {
		t.Fatalf("a person's todo at %d behind the lost event: stopped by %q, readmitted at %d, slotted %t", todo.Revision, got.StoppedBy, got.ReadmittedSeq, h.slotted())
	}
}

var linkUnderALiveTree = rootEdit{name: "a link under a live tree", field: "parent", after: liveParent}

var unlink = rootEdit{name: "an unlink", field: "parent", before: liveParent}

var linkEdits = []rootEdit{
	linkUnderALiveTree,
	unlink,
	{name: "a link under an issue Legion does not run", field: "parent", after: idleParent},
	{name: "a move", field: "parent", before: liveParent, after: idleParent},
	{name: "a rename of a linked root", field: "title", before: liveParent, after: liveParent},
}

const historyParts = 5

func sameEndsWithALink(t *testing.T, order string, rest []rootEdit, part int) {
	t.Helper()
	turn := slices.Index(slices.Sorted(maps.Keys(readOrders)), order)
	for i, history := range rootHistories {
		if i%historyParts != part-1 {
			continue
		}
		edits := []rootEdit{linkUnderALiveTree, unlink}
		if len(rest) > 0 {
			edits = append(edits, rest[i%len(rest)])
		}
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			want := endOfHistory(t, renameOfAFreeRoot, history, order)
			if ends := history.endsIn(order); ends != "" && (want.Ends != ends || want.Failing != "") || want.Kept != history.keptIn(order) ||
				want.Ends == "runs" && want.Generation > 1 && want.Start != "starts" && want.Start != firstRun {
				t.Errorf("with %s the root ends at\n%+v\nwant it %s with %d kept failures", renameOfAFreeRoot.name, want, ends, history.keptIn(order))
			}
			onLog := endOfHistoryOnTheLog(t, renameOfAFreeRoot, history, order)
			if onLog.Ends != want.Ends || onLog.Slotted != want.Slotted || onLog.Kept != want.Kept || onLog.Failing != "" {
				t.Errorf("read from its log, %s ends at\n%+v\nwant the same end as from its current state,\n%+v", renameOfAFreeRoot.name, onLog, want)
			}
			for _, edit := range edits {
				got := endOfHistory(t, edit, history, order)
				shown := got
				if edit.before == "" && got.Ends == "stopped" {
					shown.Status = want.Status
				}
				if (edit.before == "" || edit.after == "") && shown == want {
					continue
				}
				if history.unlistedWithoutALink && got.Cursor > onLog.Cursor || history.standsWithoutALink && got.Cursor < onLog.Cursor ||
					history.placeHeld && order == "by a listing after each step" && got.Cursor < onLog.Cursor {
					got.DispatchStatus, got.Cursor = onLog.DispatchStatus, onLog.Cursor
				}
				if got != onLog {
					t.Errorf("with %s the root ends at\n%+v\nwant, as with %s,\n%+v", edit.name, got, renameOfAFreeRoot.name, onLog)
				}
			}
			sameEndWhereATaskBinds(t, boundEdits[(i+turn)%len(boundEdits)], history, order, want)
		})
	}
}

func TestAHistoryWithALinkReadInOrderEndsAsOneWithoutALinkPart1(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order", nil, 1)
}

func TestAHistoryWithALinkReadInOrderEndsAsOneWithoutALinkPart2(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order", nil, 2)
}

func TestAHistoryWithALinkReadInOrderEndsAsOneWithoutALinkPart3(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order", nil, 3)
}

func TestAHistoryWithALinkReadInOrderEndsAsOneWithoutALinkPart4(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order", nil, 4)
}

func TestAHistoryWithALinkReadInOrderEndsAsOneWithoutALinkPart5(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order", nil, 5)
}

func TestAHistoryWithALinkReadLateEndsAsOneWithoutALinkPart1(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late", linkEdits[2:], 1)
}

func TestAHistoryWithALinkReadLateEndsAsOneWithoutALinkPart2(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late", linkEdits[2:], 2)
}

func TestAHistoryWithALinkReadLateEndsAsOneWithoutALinkPart3(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late", linkEdits[2:], 3)
}

func TestAHistoryWithALinkReadLateEndsAsOneWithoutALinkPart4(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late", linkEdits[2:], 4)
}

func TestAHistoryWithALinkReadLateEndsAsOneWithoutALinkPart5(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late", linkEdits[2:], 5)
}

func TestAHistoryWithALinkReadNewestFirstEndsAsOneWithoutALinkPart1(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, the newest first", nil, 1)
}

func TestAHistoryWithALinkReadNewestFirstEndsAsOneWithoutALinkPart2(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, the newest first", nil, 2)
}

func TestAHistoryWithALinkReadNewestFirstEndsAsOneWithoutALinkPart3(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, the newest first", nil, 3)
}

func TestAHistoryWithALinkReadNewestFirstEndsAsOneWithoutALinkPart4(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, the newest first", nil, 4)
}

func TestAHistoryWithALinkReadNewestFirstEndsAsOneWithoutALinkPart5(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, the newest first", nil, 5)
}

func TestAHistoryWithALinkReadAfterAListingEndsAsOneWithoutALinkPart1(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing", nil, 1)
}

func TestAHistoryWithALinkReadAfterAListingEndsAsOneWithoutALinkPart2(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing", nil, 2)
}

func TestAHistoryWithALinkReadAfterAListingEndsAsOneWithoutALinkPart3(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing", nil, 3)
}

func TestAHistoryWithALinkReadAfterAListingEndsAsOneWithoutALinkPart4(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing", nil, 4)
}

func TestAHistoryWithALinkReadAfterAListingEndsAsOneWithoutALinkPart5(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing", nil, 5)
}

func TestAHistoryWithALinkReadAfterAListingAndAnAdmissionPassEndsAsOneWithoutALinkPart1(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing and an admission pass", linkEdits[2:], 1)
}

func TestAHistoryWithALinkReadAfterAListingAndAnAdmissionPassEndsAsOneWithoutALinkPart2(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing and an admission pass", linkEdits[2:], 2)
}

func TestAHistoryWithALinkReadAfterAListingAndAnAdmissionPassEndsAsOneWithoutALinkPart3(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing and an admission pass", linkEdits[2:], 3)
}

func TestAHistoryWithALinkReadAfterAListingAndAnAdmissionPassEndsAsOneWithoutALinkPart4(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing and an admission pass", linkEdits[2:], 4)
}

func TestAHistoryWithALinkReadAfterAListingAndAnAdmissionPassEndsAsOneWithoutALinkPart5(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing and an admission pass", linkEdits[2:], 5)
}

func TestAHistoryWithALinkReadAfterARestartEndsAsOneWithoutALinkPart1(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a restart", nil, 1)
}

func TestAHistoryWithALinkReadAfterARestartEndsAsOneWithoutALinkPart2(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a restart", nil, 2)
}

func TestAHistoryWithALinkReadAfterARestartEndsAsOneWithoutALinkPart3(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a restart", nil, 3)
}

func TestAHistoryWithALinkReadAfterARestartEndsAsOneWithoutALinkPart4(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a restart", nil, 4)
}

func TestAHistoryWithALinkReadAfterARestartEndsAsOneWithoutALinkPart5(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a restart", nil, 5)
}

func TestAHistoryWithALinkWhoseTodosAreLostEndsAsOneWithoutALinkPart1(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order, each todo lost", nil, 1)
}

func TestAHistoryWithALinkWhoseTodosAreLostEndsAsOneWithoutALinkPart2(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order, each todo lost", nil, 2)
}

func TestAHistoryWithALinkWhoseTodosAreLostEndsAsOneWithoutALinkPart3(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order, each todo lost", nil, 3)
}

func TestAHistoryWithALinkWhoseTodosAreLostEndsAsOneWithoutALinkPart4(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order, each todo lost", nil, 4)
}

func TestAHistoryWithALinkWhoseTodosAreLostEndsAsOneWithoutALinkPart5(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order, each todo lost", nil, 5)
}

func TestAHistoryWithALinkReadByAListingAfterEachStepEndsAsOneWithoutALinkPart1(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "by a listing after each step", nil, 1)
}

func TestAHistoryWithALinkReadByAListingAfterEachStepEndsAsOneWithoutALinkPart2(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "by a listing after each step", nil, 2)
}

func TestAHistoryWithALinkReadByAListingAfterEachStepEndsAsOneWithoutALinkPart3(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "by a listing after each step", nil, 3)
}

func TestAHistoryWithALinkReadByAListingAfterEachStepEndsAsOneWithoutALinkPart4(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "by a listing after each step", nil, 4)
}

func TestAHistoryWithALinkReadByAListingAfterEachStepEndsAsOneWithoutALinkPart5(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "by a listing after each step", nil, 5)
}

func TestATodoOfARunningRootTakesTheUnreadVerifiedCloseBeforeIt(t *testing.T) {
	t.Parallel()
	for _, todo := range []struct {
		name, ends string
		step       rootStep
		generation uint64
	}{
		{"a person's own reopens the root", "runs", todoRoot, 2},
		{"one that a person asked the daemon for leaves it closed", "stopped", askedTodo, 1},
	} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, linkUnderALiveTree} {
			t.Run(todo.name+", "+edit.name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				hints := h.storeAll([]rootStep{editRoot, provenClose, todo.step})
				h.deliver(hints[2])
				h.admit()
				if got := h.end(); got.Ends != todo.ends || got.Generation != todo.generation || !got.ClosedOnChecks || got.Failing != "" {
					t.Errorf("a todo whose event alone arrives leaves\n%+v\nwant the verified close before it taken, and the root %s in generation %d", got, todo.ends, todo.generation)
				}
			})
		}
	}
}

func TestAListingReadsTheLogOfARootOnceForEachCloseItTakes(t *testing.T) {
	t.Parallel()
	for _, edit := range []rootEdit{renameOfAFreeRoot, linkUnderALiveTree} {
		t.Run(edit.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, edit)
			for _, listing := range []struct {
				shows    string
				steps    []rootStep
				reads    int64
				verified bool
			}{
				{shows: "a running root", steps: []rootStep{begunByPerson}},
				{shows: "its verified close", steps: []rootStep{provenClose}, reads: 1, verified: true},
				{shows: "nothing new", verified: true},
				{shows: "an edit of the closed root", steps: []rootStep{editRoot}, verified: true},
				{shows: "a todo and a person's close", steps: []rootStep{todoRoot, otherClose}, reads: 1},
				{shows: "nothing new after that close"},
			} {
				h.storeAll(listing.steps)
				before := h.served.reads.Load()
				h.list(false)
				if got, root := h.served.reads.Load()-before, h.issue(); got != listing.reads || root.VerifiedClosedRoot() != listing.verified {
					t.Errorf("a listing that shows %s reads the log %d times and leaves the close verified: %t; want %d and %t",
						listing.shows, got, root.VerifiedClosedRoot(), listing.reads, listing.verified)
				}
			}
		})
	}
}

func TestAHistoryWithALinkReadOnlyByListingsEndsAsOneWithoutALinkPart1(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "only by listings", linkEdits[2:], 1)
}

func TestAHistoryWithALinkReadOnlyByListingsEndsAsOneWithoutALinkPart2(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "only by listings", linkEdits[2:], 2)
}

func TestAHistoryWithALinkReadOnlyByListingsEndsAsOneWithoutALinkPart3(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "only by listings", linkEdits[2:], 3)
}

func TestAHistoryWithALinkReadOnlyByListingsEndsAsOneWithoutALinkPart4(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "only by listings", linkEdits[2:], 4)
}

func TestAHistoryWithALinkReadOnlyByListingsEndsAsOneWithoutALinkPart5(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "only by listings", linkEdits[2:], 5)
}

func TestAListingRecordsTheParentThatAPersonGaveAParkedRoot(t *testing.T) {
	t.Parallel()
	for _, edit := range []rootEdit{linkUnderALiveTree, unlink} {
		for park, delivered := range map[string]bool{"the park delivered": true, "the park only listed": false} {
			t.Run(edit.name+", "+park, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				if hint := h.store(parkRoot); delivered {
					h.deliver(hint)
					h.admit()
				}
				h.store(editRoot)
				h.list(false)
				h.admit()
				if got := h.end(); got.Ends != "stopped" || intake.ParentKey(h.issue().Parent) != edit.after {
					t.Errorf("a listing that shows the edit leaves %+v under parent %q, want it stopped under %q", got, intake.ParentKey(h.issue().Parent), edit.after)
				}
			})
		}
	}
}

func TestATodoReadLateBringsAStoppedRootBackHoweverFarItsRecordHasRead(t *testing.T) {
	t.Parallel()
	bringsAStoppedRootBack(t, func(h *historyRig, late []intake.IssueHint) { h.deliver(late...) })
}

func TestATodoReadNewestFirstBringsAStoppedRootBackHoweverFarItsRecordHasRead(t *testing.T) {
	t.Parallel()
	bringsAStoppedRootBack(t, func(h *historyRig, late []intake.IssueHint) {
		slices.Reverse(late)
		h.deliver(late...)
	})
}

func TestATodoThatOnlyListingsShowBringsAStoppedRootBackHoweverFarItsRecordHasRead(t *testing.T) {
	t.Parallel()
	bringsAStoppedRootBack(t, func(h *historyRig, _ []intake.IssueHint) { h.listsUntilSettled() })
}

func bringsAStoppedRootBack(t *testing.T, read func(*historyRig, []intake.IssueHint)) {
	t.Helper()
	for _, history := range []rootHistory{
		{name: "nothing after it", steps: []rootStep{parkRoot, todoRoot, editRoot}, ends: "runs"},
		{name: "a park", steps: []rootStep{parkRoot, todoRoot, editRoot, parkRoot}, ends: "stopped"},
		{name: "a close", steps: []rootStep{parkRoot, todoRoot, editRoot, otherClose}, ends: "stopped"},
		{name: "the label removed", steps: []rootStep{parkRoot, todoRoot, editRoot, unlabelled}, ends: "stopped"},
		{name: "the label removed and set again", steps: []rootStep{parkRoot, todoRoot, unlabelled, editRoot, relabelled}, ends: "stopped"},
		{name: "a park and a session's todo", steps: []rootStep{parkRoot, todoRoot, parkRoot, editRoot, sessionTodo}, ends: "stopped"},
		{name: "a park and a person's todo", steps: []rootStep{parkRoot, todoRoot, parkRoot, editRoot, todoRoot}, ends: "runs"},
	} {
		for _, edit := range slices.Concat([]rootEdit{renameOfAFreeRoot}, linkEdits, taskEdits) {
			t.Run(history.name+", "+edit.name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				h.deliver(h.store(history.steps[0]))
				h.admit()
				late := h.storeAll(history.steps[1:])
				h.exec(`update issues set last_dispatch_seq = $2, dispatch_status = $3, parent = nullif($4, ''), handed_over = $5 where key = $1`,
					xpRoot, h.board.revision(xpRoot), h.status, h.parent, h.labeled)
				if stopped := h.issue(); stopped.StoppedBy != xpRoot || stopped.Behind(late[0].Revision) {
					t.Fatalf("premise: %s is not stopped with its todo already read past: %+v", xpRoot, stopped)
				}
				read(h, late)
				h.list(false)
				h.admit()
				h.deliver()
				h.admit()
				got, root := h.end(), h.issue()
				if got.Ends != history.ends || got.Failing != "" || intake.ParentKey(root.Parent) != h.parent || history.ends == "stopped" && got.StoppedBy != xpRoot && h.status == "todo" {
					t.Errorf("the root ends at\n%+v\nunder %q, want it %s under %q", got, intake.ParentKey(root.Parent), history.ends, h.parent)
				}
			})
		}
	}
}

func TestTheOwedPassTakesBackAParentWhoseLastChildAPersonUnlinked(t *testing.T) {
	t.Parallel()
	ownStart := rootStep{status: "in_progress", session: dispatch.DaemonSession(xpRoot)}
	for _, tc := range []struct {
		name     string
		child    []rootStep
		delivers bool
	}{
		{"a child at todo", []rootStep{parkRoot, todoRoot}, true},
		{"a child in progress", []rootStep{parkRoot, todoRoot, ownStart}, true},
		{"a child in progress, the unlink only in a listing", []rootStep{parkRoot, todoRoot, ownStart}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, unlink)
			parent := func() record.Issue { return *readIssue(t, h.pool, liveParent) }
			for _, step := range tc.child {
				h.deliver(h.store(step))
				h.admit()
			}
			if waiting := parent(); waiting.Phase != phase.AwaitingChildren {
				t.Fatalf("premise: %s stands at %s, want it to wait on its child", liveParent, waiting.Phase)
			}
			if unlinked := h.store(editRoot); tc.delivers {
				h.deliver(unlinked)
			}
			h.list(false)
			h.admit()
			returned := parent()
			if len(h.broken) != 0 || returned.Phase != phase.Implementing || returned.ChildrenWait != nil {
				t.Fatalf("%s after its last child was unlinked = %+v, failed passes %q, want it back at implementing", liveParent, returned, h.broken)
			}
			if owed, paid, _ := h.w.admission.OwedPasses(); owed != paid {
				t.Fatalf("the admission pass is still owed: %d owed, %d paid", owed, paid)
			}
			h.list(false)
			h.admit()
			if again := parent(); len(h.broken) != 0 || !reflect.DeepEqual(again, returned) {
				t.Fatalf("a second pass left %+v, failed passes %q, want %+v", again, h.broken, returned)
			}
		})
	}
}

func (b *historyBoard) CloseTaskRelease(_ context.Context, issue, task string, asked dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	slot := b.tasks[0]
	if issue != xpRoot || task != slot.Key || asked.TeamRun != slot.TeamRun || asked.Attempt != slot.Attempt {
		return dispatch.TaskRelease{}, fmt.Errorf("the release of %s/%s names %+v, not the open attempt %+v", issue, task, asked, slot)
	}
	closed := time.Now()
	slot.ClosedAt, slot.ReleaseID = &closed, uuid.NewString()
	b.tasks = []dispatch.WorkflowTaskSlot{slot}
	b.closes++
	return dispatch.TaskRelease{Task: task, ReleaseID: slot.ReleaseID, ClosedAt: &closed}, nil
}

func (h *historyRig) openAttempt() {
	h.t.Helper()
	var team string
	if err := h.pool.QueryRow(h.t.Context(), `insert into task_issue_custody (issue) values ($1) returning team_run::text`, xpRoot).Scan(&team); err != nil {
		h.t.Fatal(err)
	}
	h.board.tasks = []dispatch.WorkflowTaskSlot{{ID: "slot-build", Key: "build", Role: "implementer", TeamRun: team, Attempt: uuid.NewString()}}
	h.queue.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		if snapshot.Issue != xpRoot {
			return nil
		}
		return h.w.applyTaskSnapshot(ctx, snapshot, nil, nil)
	}
}

func TestAParkAndATodoReadTogetherReleaseTheOpenAttemptOfARoot(t *testing.T) {
	t.Parallel()
	for _, edit := range append([]rootEdit{renameOfAFreeRoot}, linkEdits...) {
		t.Run(edit.name, func(t *testing.T) {
			t.Parallel()
			var inOrder rootEnd
			for _, order := range []string{"in order", "late", "late, the newest first", "late, after a listing"} {
				h := newHistoryRig(t, edit)
				h.openAttempt()
				readOrders[order](h, []rootStep{parkRoot, editRoot, todoRoot})
				h.list(false)
				h.admit()
				got := h.end()
				if order == "in order" {
					inOrder = got
				}
				if h.served.closes != 1 || got != inOrder || got.Ends != "runs" || got.Failing != "" {
					t.Errorf("read %s, the open attempt was released %d times and the root ends at\n%+v\nwant one release and\n%+v", order, h.served.closes, got, inOrder)
				}
			}
		})
	}
}

func TestAStopOfARootIsTakenThoughTheHistoryBeforeItDoesNotSettle(t *testing.T) {
	t.Parallel()
	for _, edit := range append([]rootEdit{renameOfAFreeRoot}, linkEdits...) {
		for name, listed := range map[string]bool{"the event of the stop": false, "a listing alone": true} {
			t.Run(edit.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				h.store(provenClose)
				h.board.store(xpRoot, "result.recorded", gcPerson, map[string]any{"issue": xpRoot, "check_issue": xpRoot,
					"check_block_id": "default-doc", "verdict": "fail", "commit_sha": "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"})
				h.store(rootStep{status: "in_progress"})
				h.store(editRoot)
				stop := h.store(parkRoot)
				after := h.issue().LastDispatchSeq
				closed, err := intake.ReadUnobservedTaskClose(t.Context(), h.board.EventsPage, xpRoot, after, stop.Revision)
				if err != nil || closed.Event == 0 {
					t.Fatalf("premise: the missed close reads as %+v, %v, want a verified close", closed, err)
				}
				missed := closed.Fact.(intake.DispatchIssue)
				if _, err := intake.ReadTaskReopenProgress(t.Context(), h.board.EventsPage, xpRoot, missed.Seq, stop.Revision, *missed.VerifiedCloseAt); err == nil {
					t.Fatal("premise: the history after the missed close settles")
				}
				if !listed {
					h.deliver(stop)
				}
				h.list(false)
				h.admit()
				if got := h.end(); got.Ends != "stopped" || got.StoppedBy != xpRoot || got.Slotted || got.Failing != "" {
					t.Fatalf("a person's stop after a history that does not settle leaves %+v, want the root stopped", got)
				}
				h.deliver(h.store(todoRoot))
				h.admit()
				h.list(false)
				if got := h.end(); got.Ends != "runs" || got.Failing != "" {
					t.Fatalf("a person's todo after that stop leaves %+v, want the root to run", got)
				}
			})
		}
	}
}

func TestAStopFromAboveHoldsARootWhoseOlderTodoIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, edit := range append([]rootEdit{renameOfAFreeRoot}, linkEdits...) {
		for name, read := range map[string]func(h *historyRig, todo, edited, stop intake.IssueHint){
			"in order": func(h *historyRig, todo, edited, stop intake.IssueHint) {
				h.deliver(todo)
				h.admit()
				h.deliver(edited, stop)
			},
			"the stop first": func(h *historyRig, todo, edited, stop intake.IssueHint) { h.deliver(stop, edited, todo) },
		} {
			t.Run(edit.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				h.deliver(h.store(parkRoot))
				todo, edited := h.store(todoRoot), h.store(editRoot)
				stop := h.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": liveParent, "by_seq": 1, "cause": "backlog"})
				read(h, todo, edited, stop)
				reload := intake.IssueHint{Issue: xpRoot, Revision: h.board.revision(xpRoot), Reload: true}
				for again, run := range map[string]func(){
					"its event": func() { h.deliver(todo) }, "a reload": func() { h.deliver(reload) }, "a listing": func() { h.list(false) }, "a restart": h.restart,
				} {
					run()
					h.admit()
					if got := h.end(); got.Ends != "stopped" || got.StoppedBy == "" || got.Slotted || got.Failing != "" {
						t.Fatalf("%s brings the older todo again and leaves %+v, want the root stopped", again, got)
					}
				}
				h.deliver(h.store(todoRoot))
				h.admit()
				h.list(false)
				if got := h.end(); got.Ends != "runs" || got.Failing != "" {
					t.Fatalf("a person's later todo leaves %+v, want the root to run", got)
				}
			})
		}
	}
}

type provenCloseBoard struct {
	*historyBoard
	close intake.IssueHint
}

func (b provenCloseBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.historyBoard.WorkflowSnapshot(ctx, key)
	if err == nil && key == xpRoot {
		lifecycle := *snapshot.Lifecycle
		lifecycle.Readmission = &report.TaskReadmission{CloseWasRoot: true, RootStartFenceSeq: snapshot.Revision,
			Close: &report.TaskLifecycleEventRef{ID: b.close.Event, Seq: b.close.Revision}}
		snapshot.Lifecycle = &lifecycle
	}
	return snapshot, err
}

func TestALabelRemovedWhileTheDaemonWasAwayStopsARootClosedOnItsChecks(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, renameOfAFreeRoot)
	h.served.omitLifecycle = false
	board := provenCloseBoard{historyBoard: h.served, close: h.store(provenClose)}
	h.w.dispatch, h.queue.client = board, board
	h.deliver(board.close)
	h.admit()
	if root := h.issue(); !root.VerifiedClosedRoot() || root.StoppedBy != "" {
		t.Fatalf("premise: the root is %+v, want it closed on its checks with no stop", root)
	}
	removed := h.store(unlabelled)
	h.deliver(intake.IssueHint{Issue: xpRoot, Revision: removed.Revision, Reload: true})
	h.admit()
	if root := h.issue(); root.StoppedBy != xpRoot || root.StopSeq != removed.Revision || root.HandedOver || len(h.failing) > 0 {
		t.Errorf("after a read that shows the removed label the root is %+v and fails %v, want it stopped at %d without its label", root, h.failing, removed.Revision)
	}
}
