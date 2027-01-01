package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type readFailingOnce struct {
	*historyBoard
	reads, fails atomic.Int64
	failure      error
}

func (b *readFailingOnce) unanswered(key string) error {
	if key == xpRoot && b.reads.Add(1) == b.fails.Load() {
		if b.failure != nil {
			return b.failure
		}
		return &dispatch.TransientError{Err: errors.New("Dispatch does not answer this read")}
	}
	return nil
}

func (b *readFailingOnce) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if err := b.unanswered(key); err != nil {
		return dispatch.EventPage{}, err
	}
	return b.historyBoard.EventsPage(ctx, key, after)
}

func (b *readFailingOnce) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if err := b.unanswered(key); err != nil {
		return nil, err
	}
	return b.historyBoard.EventsAfter(ctx, key, after)
}

func (b *readFailingOnce) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if err := b.unanswered(key); err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	return b.historyBoard.WorkflowSnapshot(ctx, key)
}

type listedEnd struct {
	rootEnd
	told string
}

func (b *readFailingOnce) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if err := b.unanswered(key); err != nil {
		return dispatch.Issue{}, err
	}
	return b.historyBoard.IssueRow(ctx, key)
}

func (b *readFailingOnce) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if err := b.unanswered(key); err != nil {
		return nil, false, err
	}
	return b.historyBoard.IssueEvent(ctx, key, id)
}

func TestAFreeRootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOncePart1(t *testing.T) {
	t.Parallel()
	endsAsShownWithAFailedRead(t, renameOfAFreeRoot, 1)
}

func TestAFreeRootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOncePart2(t *testing.T) {
	t.Parallel()
	endsAsShownWithAFailedRead(t, renameOfAFreeRoot, 2)
}

func TestAFreeRootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOncePart3(t *testing.T) {
	t.Parallel()
	endsAsShownWithAFailedRead(t, renameOfAFreeRoot, 3)
}

func TestALinkedRootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOncePart1(t *testing.T) {
	t.Parallel()
	endsAsShownWithAFailedRead(t, linkEdits[len(linkEdits)-1], 1)
}

func TestALinkedRootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOncePart2(t *testing.T) {
	t.Parallel()
	endsAsShownWithAFailedRead(t, linkEdits[len(linkEdits)-1], 2)
}

func TestALinkedRootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOncePart3(t *testing.T) {
	t.Parallel()
	endsAsShownWithAFailedRead(t, linkEdits[len(linkEdits)-1], 3)
}

func TestABoundRootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOncePart1(t *testing.T) {
	t.Parallel()
	endsAsShownWithAFailedRead(t, renameOfABoundRoot, 1)
}

func TestABoundRootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOncePart2(t *testing.T) {
	t.Parallel()
	endsAsShownWithAFailedRead(t, renameOfABoundRoot, 2)
}

func TestABoundRootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOncePart3(t *testing.T) {
	t.Parallel()
	endsAsShownWithAFailedRead(t, renameOfABoundRoot, 3)
}

const failedReadParts = 3

func endsAsShownWithAFailedRead(t *testing.T, edit rootEdit, part int) {
	t.Helper()
	for i, history := range []rootHistory{
		{name: "known close, todo, a person's close, todo", known: 1, steps: []rootStep{provenClose, todoRoot, otherClose, todoRoot}, ends: "runs"},
		{name: "known close, todo, a person's close, a session's todo", known: 1, steps: []rootStep{provenClose, todoRoot, otherClose, sessionTodo}, ends: "runs"},
		{name: "known close, todo, a person's close", known: 1, steps: []rootStep{provenClose, todoRoot, otherClose}, ends: "stopped"},
		{name: "a close, todo, a person's close, todo", steps: []rootStep{provenClose, todoRoot, otherClose, todoRoot}, ends: "runs"},
		{name: "a close", steps: []rootStep{provenClose}, ends: "stopped"},
		{name: "a person's close, label removed", steps: []rootStep{otherClose, unlabelled}, ends: "stopped"},
		{name: "a close, label removed", steps: []rootStep{provenClose, unlabelled}, ends: "stopped"},
		{name: "known park, todo", known: 1, steps: []rootStep{parkRoot, todoRoot}, ends: "runs"},
		{name: "park, edit", steps: []rootStep{parkRoot, editRoot}, ends: "stopped", placeHeld: true},
		{name: "label removed, a person's close", steps: []rootStep{unlabelled, otherClose}, ends: "stopped"},
		{name: "label removed, a close", steps: []rootStep{unlabelled, provenClose}, ends: "stopped"},
		{name: "a close, park, a person's close", steps: []rootStep{provenClose, parkRoot, otherClose}, ends: "stopped"},
		{name: "a close, todo, a person's close", steps: []rootStep{provenClose, todoRoot, otherClose}, ends: "stopped"},
		{name: "a close, an asked todo, a person's close", steps: []rootStep{provenClose, askedTodo, otherClose}, ends: "stopped"},
		{name: "a person's close, todo", steps: []rootStep{otherClose, todoRoot}, ends: "runs"},
		{name: "a person's close, an asked todo", steps: []rootStep{otherClose, askedTodo}, ends: "runs"},
		{name: "a stop from above, park", steps: []rootStep{stopFromAbove, parkRoot}, ends: "stopped"},
		{name: "a stop from above, label removed", steps: []rootStep{stopFromAbove, unlabelled}, ends: "stopped"},
		{name: "a stop from above, a person's close", steps: []rootStep{stopFromAbove, otherClose}, ends: "stopped"},
		{name: "a stop from above, a close", steps: []rootStep{stopFromAbove, provenClose}, ends: "stopped"},
		{name: "a stop from above, an asked todo", steps: []rootStep{stopFromAbove, askedTodo}, ends: "runs"},
		{name: "a stop from above, todo", steps: []rootStep{stopFromAbove, todoRoot}, ends: "runs"},
		{name: "park, an asked todo", steps: []rootStep{parkRoot, askedTodo}, ends: "runs"},
		{name: "a session's park, an asked todo", steps: []rootStep{sessionPark, askedTodo}, ends: "runs"},
		{name: "known close, park", known: 1, steps: []rootStep{provenClose, parkRoot}, ends: "stopped"},
	} {
		if i%failedReadParts != part-1 {
			continue
		}
		for _, read := range []string{"a listing", "a restart"} {
			t.Run(history.name+", by "+read, func(t *testing.T) {
				t.Parallel()
				listedOnce := func(fails int64, shown func(listedEnd) bool) (end listedEnd, reads int64) {
					h := newHistoryRig(t, edit)
					for _, step := range history.steps[:history.known] {
						h.deliver(h.store(step))
						h.admit()
					}
					board := &readFailingOnce{historyBoard: h.served}
					h.w.dispatch, h.queue.client = board, board
					board.fails.Store(fails)
					h.storeAll(history.steps[history.known:])
					if read == "a restart" {
						h.restartOn(board)
					}
					h.list(false)
					testwait.Holds(10*time.Second, testwait.Poll, func() bool {
						h.admit()
						end, reads = listedEnd{}, board.reads.Load()
						if err := h.pool.QueryRow(t.Context(), `select coalesce(string_agg(told, ', ' order by told), '') from (
							select issue || ' ' || kind || ' ' || coalesce(payload->>'kind', '') || ' ' || coalesce(payload->>'role', '') as told from outbox where kind <> 'status') notices`).Scan(&end.told); err != nil {
							t.Fatal(err)
						}
						end.rootEnd = h.end()
						return shown(end)
					})
					return end, reads
				}
				want, reads := listedOnce(0, func(listedEnd) bool { return true })
				if want.Ends != history.ends || want.Failing != "" || reads == 0 {
					t.Fatalf("premise: %s answered in full reads %d times and leaves\n%+v\nwant it %s", read, reads, want, history.ends)
				}
				asWanted := func(got listedEnd) bool {
					if history.placeHeld && got.Cursor < want.Cursor {
						got.Cursor = want.Cursor
					}
					return got == want
				}
				for failed := int64(1); failed <= reads; failed++ {
					if got, _ := listedOnce(failed, asWanted); !asWanted(got) {
						t.Errorf("with read %d of %d not answered once the root ends at\n%+v\nwant\n%+v", failed, reads, got, want)
					}
				}
			})
		}
	}
}

type gapLogBoard struct {
	*historyBoard
	lacks int64
}

func (b gapLogBoard) without(events []json.RawMessage) []json.RawMessage {
	return slices.DeleteFunc(slices.Clone(events), func(raw json.RawMessage) bool {
		var event struct {
			Seq int64 `json:"seq"`
		}
		return json.Unmarshal(raw, &event) == nil && event.Seq == b.lacks
	})
}

func (b gapLogBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := b.historyBoard.EventsPage(ctx, key, after)
	if key == xpRoot {
		page.Events = b.without(page.Events)
	}
	return page, err
}

func (b gapLogBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	events, err := b.historyBoard.EventsAfter(ctx, key, after)
	if key == xpRoot {
		events = b.without(events)
	}
	return events, err
}

func TestALogThatCannotBeUsedHoldsAReadmittedRootsStartOnlyAfterAVerifiedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ends  rootStep
		waits bool
	}{
		{name: "after a park", ends: parkRoot},
		{name: "after a verified close", ends: provenClose, waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			serving := h.issue().Generation
			for _, step := range []rootStep{tc.ends, todoRoot} {
				h.deliver(h.store(step))
				h.admit()
			}
			if got := h.issue(); got.Readmitted() == nil {
				t.Fatalf("premise: the person's todo did not re-admit the root: %+v", got)
			}
			board := gapLogBoard{h.served, h.issue().LastDispatchSeq + 1}
			h.w.dispatch, h.queue.client = board, board
			h.storeAll([]rootStep{editRoot, editRoot})
			if err := h.startReadmittedArchitect(serving); errors.Is(err, supervise.ErrLaunchWaits) != tc.waits || !tc.waits && err != nil {
				t.Errorf("the start over a log that lacks an event = %v, want a wait %t", err, tc.waits)
			}
		})
	}
}

type rangeUnansweredOnce struct {
	*historyBoard
	after int64
	asked atomic.Int64
}

func (b *rangeUnansweredOnce) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if key == xpRoot && after == b.after && b.asked.Add(1) == 1 {
		return dispatch.EventPage{}, &dispatch.TransientError{Err: errors.New("Dispatch does not answer this read")}
	}
	return b.historyBoard.EventsPage(ctx, key, after)
}

func (h *historyRig) parentInRecord() string {
	h.t.Helper()
	got := h.issue()
	return intake.ParentKey(got.Parent)
}

func TestAnEditOfARootsParentBehindALostEventIsTakenByTheNextListing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		edit   rootEdit
		behind []rootStep
	}{
		{name: "a link", edit: linkUnderALiveTree, behind: []rootStep{editRoot}},
		{name: "an unlink", edit: unlink, behind: []rootStep{editRoot}},
		{name: "a move", edit: linkEdits[3], behind: []rootStep{editRoot}},
		{name: "a link, then a stop by the new parent", edit: linkUnderALiveTree, behind: []rootStep{editRoot, stopFromAbove}},
		{name: "a stop by the old parent, then an unlink", edit: unlink, behind: []rootStep{stopFromAbove, editRoot}},
	} {
		for _, first := range []string{"a listing", "the stop"} {
			stop := slices.Index(tc.behind, stopFromAbove)
			if first == "the stop" && stop < 0 {
				continue
			}
			t.Run(tc.name+", "+first+" read first", func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, tc.edit)
				h.deliver(h.store(parkRoot))
				h.admit()
				todo := h.store(todoRoot)
				lost := h.store(rootStep{})
				behind := h.storeAll(tc.behind)
				board := gapLogBoard{h.served, lost.Revision}
				h.w.dispatch, h.queue.client = board, board
				h.deliver(todo)
				h.admit()
				if len(h.failing) > 0 {
					t.Fatalf("the person's todo is tried again over a log that lacks a later event: %v", h.failing)
				}
				if got := h.issue(); got.StoppedBy != "" || got.ReadmittedSeq != todo.Revision || h.parentInRecord() != tc.edit.before {
					t.Fatalf("before the next listing the root has parent %q and is %+v, want it readmitted with parent %q", h.parentInRecord(), got, tc.edit.before)
				}
				if first == "the stop" {
					h.deliver(behind[stop])
				}
				h.list(false)
				h.admit()
				if got := h.parentInRecord(); got != tc.edit.after {
					t.Errorf("after the next listing the record has parent %q, want %q", got, tc.edit.after)
				}
				want := "runs"
				if stop >= 0 {
					want = "stopped"
					if first == "a listing" {
						t.Logf("by the listing alone: %+v", h.issue())
						h.deliver(behind[stop])
						h.admit()
					}
				}
				if got := h.end(); got.Ends != want || got.Failing != "" || want == "stopped" && got.StoppedBy != liveParent {
					t.Errorf("the root ends at\n%+v\nwant it %s", got, want)
				}
			})
		}
	}
}

func TestTheDaemonsOlderTodoLeavesARootThatIsStoppedAgain(t *testing.T) {
	t.Parallel()
	for _, edit := range []rootEdit{renameOfAFreeRoot, linkEdits[4]} {
		for _, tc := range []struct {
			name string
			stop rootStep
			by   string
		}{
			{name: "a park", stop: parkRoot, by: xpRoot},
			{name: "a stop from above", stop: stopFromAbove, by: liveParent},
		} {
			t.Run(edit.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				h.deliver(h.store(parkRoot))
				h.admit()
				older := h.store(askedTodo)
				h.deliver(h.store(todoRoot))
				h.admit()
				if got := h.issue(); got.StoppedBy != "" || got.ReadmittedSeq <= older.Revision {
					t.Fatalf("premise: the person's todo did not readmit the root: %+v", got)
				}
				h.deliver(h.store(tc.stop))
				h.admit()
				stopped := h.issue()
				if stopped.StoppedBy != tc.by {
					t.Fatalf("premise: the root is stopped by %q, want %q", stopped.StoppedBy, tc.by)
				}
				if tc.by == liveParent {
					h.w.dispatch = unreadableLogBoard{h.served}
					h.deliver(older)
					if len(h.failing) == 0 {
						t.Error("the daemon's older todo of a stopped root did not read the root's log")
					}
					h.w.dispatch = h.served
				}
				h.deliver(older)
				h.admit()
				if got := h.issue(); got.StoppedBy != tc.by || got.StopSeq != stopped.StopSeq || got.Generation != stopped.Generation || h.slotted() || len(h.failing) > 0 {
					t.Errorf("after the daemon's older todo the root is %+v and fails %v, want it as the later stop left it, %+v", got, h.failing, stopped)
				}
			})
		}
	}
}

func TestAnEditOfARootsParentIsReadAgainWhereDispatchDidNotAnswer(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, linkUnderALiveTree)
	h.deliver(h.store(parkRoot))
	h.admit()
	todo := h.store(todoRoot)
	h.store(editRoot)
	board := &rangeUnansweredOnce{historyBoard: h.served, after: todo.Revision}
	h.w.dispatch, h.queue.client = board, board
	h.deliver(todo)
	h.admit()
	if got := h.parentInRecord(); got != liveParent || len(h.failing) > 0 || board.asked.Load() < 2 {
		t.Fatalf("after %d reads behind the todo, the first not answered, the record has parent %q and fails %v, want %q from the event alone",
			board.asked.Load(), got, h.failing, liveParent)
	}
}

func TestACloseAndALaterTodoThatListingsShowAreTakenWhereTheLogCannotBeUsed(t *testing.T) {
	t.Parallel()
	for _, history := range []rootHistory{
		{name: "edit, a person's close", steps: []rootStep{editRoot, otherClose}},
		{name: "edit, a verified close", steps: []rootStep{editRoot, provenClose}},
		{name: "a person's close, label removed", steps: []rootStep{otherClose, unlabelled}},
		{name: "known close, todo, a person's close", known: 1, steps: []rootStep{provenClose, todoRoot, otherClose}},
	} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, linkUnderALiveTree} {
			for lacks := range len(history.steps) - history.known + 1 {
				log := fmt.Sprintf("the log lacks missed event %d", lacks)
				if lacks == 0 {
					log = "Dispatch refuses the log"
				}
				t.Run(history.name+", "+edit.name+", "+log, func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, edit)
					for _, step := range history.steps[:history.known] {
						h.deliver(h.store(step))
						h.admit()
					}
					if lacks == 0 {
						h.w.dispatch = unreadableLogBoard{h.served}
					} else {
						board := gapLogBoard{h.served, h.issue().LastDispatchSeq + int64(lacks)}
						h.w.dispatch, h.queue.client = board, board
					}
					h.storeAll(history.steps[history.known:])
					h.list(false)
					h.admit()
					if got := h.end(); got.Ends != "stopped" {
						t.Fatalf("a listing that shows the close leaves %+v, want the root stopped", got)
					}
					if !h.labeled {
						return
					}
					h.store(todoRoot)
					h.list(false)
					h.admit()
					if got := h.end(); got.Ends != "runs" {
						t.Errorf("a listing that shows a person's todo after that close leaves %+v, want the root running", got)
					}
				})
			}
		}
	}
}

func TestAClosedRootKeepsTheReadErrorClassificationAfterFindingItsVerifiedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failure error
		refused bool
	}{
		{name: "refused", failure: errors.New("the log cannot be read"), refused: true},
		{name: "unanswered", failure: &dispatch.TransientError{Err: errors.New("Dispatch did not answer")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			h.store(editRoot)
			h.store(provenClose)
			h.store(unlabelled)
			snapshot, err := h.served.WorkflowSnapshot(t.Context(), xpRoot)
			if err != nil {
				t.Fatal(err)
			}
			board := &readFailingOnce{historyBoard: h.served, failure: tc.failure}
			board.fails.Store(2)
			h.w.dispatch = board
			_, err = h.queue.recoverVerifiedCloseBeforeTaskStop(t.Context(), snapshot, snapshot.Revision)
			if got := board.reads.Load(); got != 2 || !errors.Is(err, tc.failure) {
				t.Fatalf("want the read after finding the verified close to fail, got %d reads and error %v", got, err)
			}
			if got := errors.Is(err, intake.ErrTaskLogUnusable); got != tc.refused {
				t.Fatalf("listing fallback sees unusable history %t, want %t: %v", got, tc.refused, err)
			}
		})
	}
}
