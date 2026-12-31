package daemon

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var linkUnderALiveTree = rootEdit{name: "a link under a live tree", field: "parent", after: liveParent}

var unlink = rootEdit{name: "an unlink", field: "parent", before: liveParent}

var linkEdits = []rootEdit{
	linkUnderALiveTree,
	unlink,
	{name: "a link under an issue Legion does not run", field: "parent", after: idleParent},
	{name: "a move", field: "parent", before: liveParent, after: idleParent},
	{name: "a rename of a linked root", field: "title", before: liveParent, after: liveParent},
}

func sameEndsWithALink(t *testing.T, order string, edits []rootEdit) {
	t.Helper()
	for _, history := range rootHistories {
		if slices.Contains(history.unsettledRead, order) {
			continue
		}
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			want := endOfHistory(t, renameOfAFreeRoot, history, order)
			if ends := history.endsIn(order); ends != "" && (want.Ends != ends || want.Failing != "") || want.Kept != history.keptIn(order) ||
				want.Ends == "runs" && want.Generation > 1 && want.Start != "starts" && want.Start != firstRun {
				t.Errorf("with %s the root ends at\n%+v\nwant it %s with %d kept failures", renameOfAFreeRoot.name, want, ends, history.keptIn(order))
			}
			for _, edit := range edits {
				got := endOfHistory(t, edit, history, order)
				if history.unlistedWithoutALink && got.Cursor > want.Cursor {
					got.DispatchStatus, got.Cursor = want.DispatchStatus, want.Cursor
				}
				if got != want {
					t.Errorf("with %s the root ends at\n%+v\nwant, as with %s,\n%+v", edit.name, got, renameOfAFreeRoot.name, want)
				}
			}
		})
	}
}

func TestAHistoryWithALinkReadInOrderEndsAsOneWithoutALink(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order", []rootEdit{linkUnderALiveTree, unlink})
}

func TestAHistoryWithALinkReadLateEndsAsOneWithoutALink(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late", linkEdits)
}

func TestAHistoryWithALinkReadNewestFirstEndsAsOneWithoutALink(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, the newest first", []rootEdit{linkUnderALiveTree, unlink})
}

func TestAHistoryWithALinkReadAfterAListingEndsAsOneWithoutALink(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing", []rootEdit{linkUnderALiveTree, unlink})
}

func TestAHistoryWithALinkReadAfterAListingAndAnAdmissionPassEndsAsOneWithoutALink(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a listing and an admission pass", linkEdits)
}

func TestAHistoryWithALinkReadAfterARestartEndsAsOneWithoutALink(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "late, after a restart", []rootEdit{linkUnderALiveTree, unlink})
}

func TestAHistoryWithALinkWhoseTodosAreLostEndsAsOneWithoutALink(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "in order, each todo lost", []rootEdit{linkUnderALiveTree, unlink})
}

func TestAHistoryWithALinkReadByAListingAfterEachStepEndsAsOneWithoutALink(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "by a listing after each step", []rootEdit{linkUnderALiveTree, unlink})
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
				{shows: "its verified close", steps: []rootStep{verifiedClose}, reads: 1, verified: true},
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

func TestAHistoryWithALinkReadOnlyByListingsEndsAsOneWithoutALink(t *testing.T) {
	t.Parallel()
	sameEndsWithALink(t, "only by listings", linkEdits)
}

func TestATodoBringsAStoppedRootBackHoweverFarItsRecordHasRead(t *testing.T) {
	t.Parallel()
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
				for order, read := range map[string]func(*historyRig, []intake.IssueHint){
					"its events arrive late": func(h *historyRig, late []intake.IssueHint) { h.deliver(late...) },
					"its events arrive late, the newest first": func(h *historyRig, late []intake.IssueHint) {
						slices.Reverse(late)
						h.deliver(late...)
					},
					"only listings show it": func(h *historyRig, _ []intake.IssueHint) { h.listsUntilSettled() },
				} {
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
						t.Errorf("%s: the root ends at\n%+v\nunder %q, want it %s under %q", order, got, intake.ParentKey(root.Parent), history.ends, h.parent)
					}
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
				h.store(verifiedClose)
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
