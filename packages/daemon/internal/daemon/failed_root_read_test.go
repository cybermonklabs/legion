package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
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

func (h *historyRig) parentInRecord() string {
	h.t.Helper()
	got := h.issue()
	return intake.ParentKey(got.Parent)
}

func TestAStopAfterAnEditOfTheLinkBehindAnEventThatDispatchCannotReturnEndsTheRoot(t *testing.T) {
	t.Parallel()
	for _, readmitted := range []bool{false, true} {
		for _, link := range []struct {
			rootEdit
			how    string
			step   rootStep
			before string
			waits  bool
		}{
			{linkUnderALiveTree, "by its event", editRoot, "", false},
			{linkUnderALiveTree, "by a listing", editRoot, "", false},
			{linkUnderALiveTree, "with a move in one event", rootStep{edits: true, status: "testing", session: "ses_other"}, "", false},
			{linkUnderALiveTree, "after another link, both read late", editRoot, idleParent, false},
			{unlink, "by a listing", editRoot, "", false},
			{unlink, "by a listing at todo", editRoot, "", true},
			{rootEdit{name: "a title", field: "title", before: liveParent, after: liveParent}, "by a listing at todo", editRoot, "", true},
		} {
			listed := strings.HasPrefix(link.how, "by a listing")
			for _, tc := range []struct {
				name   string
				stop   rootStep
				by     string
				listed bool
			}{
				{name: "a park", stop: parkRoot, by: xpRoot},
				{name: "a park that only a listing shows", stop: parkRoot, by: xpRoot, listed: true},
				{name: "a stop from above", stop: stopFromAbove, by: liveParent},
			} {
				if tc.by == liveParent && link.after == "" {
					continue
				}
				t.Run(fmt.Sprintf("readmitted %t, %s %s, %s", readmitted, link.name, link.how, tc.name), func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, link.rootEdit)
					if readmitted {
						h.deliver(h.store(parkRoot))
						h.admit()
						h.deliver(h.store(todoRoot))
						h.admit()
					}
					if !link.waits {
						h.deliver(h.store(begunBySome))
					}
					lost := h.store(rootStep{})
					var edits []intake.IssueHint
					if link.before != "" {
						h.edit = rootEdit{field: "parent", after: link.before}
						edits = append(edits, h.store(editRoot))
						h.edit = link.rootEdit
					}
					edits = append(edits, h.store(link.step))
					board := gapLogBoard{h.served, lost.Revision}
					h.w.dispatch, h.queue.client = board, board
					if listed {
						h.list(false)
					} else {
						h.deliver(edits...)
					}
					h.admit()
					generation := h.issue().Generation

					stop := h.store(tc.stop)
					if tc.listed {
						h.list(false)
					} else {
						h.deliver(stop)
					}
					h.admit()
					if got := h.issue(); got.StoppedBy != tc.by || h.slotted() || len(h.failing) > 0 {
						t.Fatalf("after the stop the root fails %v, slotted %t, and is %+v, want it stopped by %s", h.failing, h.slotted(), got, tc.by)
					}

					todo := h.store(todoRoot)
					h.deliver(todo)
					h.admit()
					if tc.by == liveParent && h.parentInRecord() == "" {
						if got := h.end(); got.Ends != "stopped" || got.StoppedBy != liveParent {
							t.Errorf("after a person's todo the root ends at\n%+v\nwant it stopped: only the log shows that the todo came after the stop from above", got)
						}
						return
					}
					if got := h.issue(); got.StoppedBy != "" || got.ReadmittedSeq != todo.Revision || got.Generation != generation+1 || h.parentInRecord() != link.after {
						t.Errorf("after a person's todo the root has parent %q and is %+v, want it to run again with parent %q", h.parentInRecord(), got, link.after)
					}
					if got := h.end(); got.Ends != "runs" || got.Failing != "" {
						t.Errorf("the root ends at\n%+v\nwant it running", got)
					}
				})
			}
		}
	}
}

func TestAStopAndAPersonsTodoOfALinkedRootNeedNoLogBeforeThem(t *testing.T) {
	t.Parallel()
	for _, bound := range []bool{false, true} {
		for _, tc := range []struct {
			name      string
			verifying bool
			hidden    rootStep
			steps     []rootStep
			order     string
			ends      string
			restarts  bool
		}{
			{name: "a person's park, a session's park and its todo", hidden: rootStep{status: "icebox"}, steps: []rootStep{sessionPark, sessionTodo}, ends: "stopped"},
			{name: "a person's park, a session's park and a person's todo", hidden: rootStep{status: "icebox"}, steps: []rootStep{sessionPark, todoRoot}, ends: "runs", restarts: true},
			{name: "a close with proof, a person's park and a session's todo", hidden: provenClose, steps: []rootStep{parkRoot, sessionTodo}, ends: "stopped"},
			{name: "a stop from above read after a person's later todo", steps: []rootStep{stopFromAbove, todoRoot}, order: "late", ends: "runs", restarts: true},
			{name: "a stop from above read after a listing that shows a person's later todo", steps: []rootStep{stopFromAbove, todoRoot}, order: "late to a listing", ends: "runs", restarts: true},
			{name: "a stop from above and a person's later todo by a listing", steps: []rootStep{stopFromAbove, todoRoot}, order: "listed at the last", ends: "runs", restarts: true},
			{name: "a stop from above and the daemon's later todo that a person asked for", steps: []rootStep{stopFromAbove, askedTodo}, ends: "runs", restarts: true},
			{name: "a missed stop from above and the daemon's later todo that a person asked for", steps: []rootStep{stopFromAbove, askedTodo}, order: "only the last", ends: "runs", restarts: true},
			{name: "a stop from above and, by a listing, the daemon's later todo that a person asked for", steps: []rootStep{stopFromAbove, askedTodo}, order: "last by a listing", ends: "runs", restarts: true},
			{name: "a stop from above and the daemon's later todo that a person asked for by a listing", steps: []rootStep{stopFromAbove, askedTodo}, order: "listed at the last", ends: "runs", restarts: true},
			{name: "a stop from above and the daemon's later todo that a person asked for after a restart", steps: []rootStep{stopFromAbove, askedTodo}, order: "restarted", ends: "runs", restarts: true},
			{name: "a stop from above and the daemon's later todo that nobody asked for", steps: []rootStep{stopFromAbove, unaskedTodo}, ends: "stopped"},
			{name: "a close with proof and the daemon's later todo that a person asked for", steps: []rootStep{provenClose, askedTodo}, ends: "stopped"},
			{name: "a close with proof, a stop from above and, by its event, the daemon's later todo that a person asked for", steps: []rootStep{provenClose, stopFromAbove, askedTodo}, order: "only the last"},
			{name: "a close with proof, a person's todo, a stop from above and the daemon's later todo that a person asked for", steps: []rootStep{provenClose, todoRoot, stopFromAbove, askedTodo}, order: "the last two", ends: "runs", restarts: true},
			{name: "a stop from above and the controller's later todo by a listing", steps: []rootStep{stopFromAbove, controlTodo}, order: "listed at the last", ends: "stopped"},
			{name: "a person's park, a session's park and an edit by a listing, and the session's todo", hidden: rootStep{status: "icebox"}, steps: []rootStep{sessionPark.withEdit(), editRoot, sessionTodo}, order: "listed until the last", ends: "stopped"},
			{name: "a person's todo and a park", steps: []rootStep{todoRoot, parkRoot}, ends: "stopped"},
			{name: "a person's todo and a stop from above", steps: []rootStep{todoRoot, stopFromAbove}, ends: "stopped"},
			{name: "at verifying, a close with proof and a session's todo", verifying: true, hidden: provenClose, steps: []rootStep{sessionTodo}},
			{name: "at verifying, a close with proof and a session's todo by a listing", verifying: true, hidden: provenClose, steps: []rootStep{sessionTodo}, order: "listed"},
			{name: "at verifying, a close with proof and a person's todo", verifying: true, hidden: provenClose, steps: []rootStep{todoRoot}, ends: "runs"},
			{name: "at verifying, a close with proof and a person's todo by a listing", verifying: true, hidden: provenClose, steps: []rootStep{todoRoot}, order: "listed", ends: "runs", restarts: true},
		} {
			if bound && tc.verifying {
				continue
			}
			t.Run(fmt.Sprintf("%s, bound %t", tc.name, bound), func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, rootEdit{field: "title", before: liveParent, after: liveParent, bound: bound})
				if tc.verifying {
					h.exec(`update issues set phase = 'verifying' where key = $1`, xpRoot)
				}
				board := gapLogBoard{h.served, h.store(tc.hidden).Revision}
				h.w.dispatch, h.queue.client = board, board
				var late []intake.IssueHint
				for i, step := range tc.steps {
					hint := h.store(step)
					order, last := tc.order, i == len(tc.steps)-1
					switch {
					case order == "listed until the last" && i == 0, order == "listed at the last" && !last,
						order == "only the last" && !last, order == "restarted" && !last, order == "the last two" && i < len(tc.steps)-2:
						continue
					case order == "listed until the last" && !last, order == "listed at the last", order == "last by a listing" && last:
						order = "listed"
					case order == "late to a listing" && !last:
						order = "late"
					case order == "late to a listing":
						order = "listed"
					}
					switch order {
					case "late":
						late = append([]intake.IssueHint{hint}, late...)
					case "listed":
						h.list(false)
						h.admit()
					case "restarted":
						h.restart()
						h.admit()
					default:
						h.deliver(hint)
						h.admit()
					}
				}
				h.deliver(late...)
				h.admit()
				got, root := h.end(), h.issue()
				if restarted := root.ReadmittedSeq > 0; tc.ends != "" && got.Ends != tc.ends || tc.restarts && !restarted || tc.ends != "runs" && restarted {
					t.Errorf("the root ends at\n%+v\n%+v\nwant it %q and started again %t", got, root, tc.ends, tc.restarts)
				}
			})
		}
	}
}

func TestTheDaemonsOlderTodoLeavesARootThatIsStoppedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop rootStep
		by   string
		log  bool
	}{
		{name: "a park", stop: parkRoot, by: xpRoot},
		{name: "a stop from above", stop: stopFromAbove, by: liveParent},
		{name: "a stop from above, by a Dispatch that gives no lifecycle", stop: stopFromAbove, by: liveParent, log: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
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
			if tc.log {
				h.served.omitLifecycle = true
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

func TestAPersonsTodoStartsARootThatAStopFromAboveReachedAfterAListingShowedItsLostLink(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"its event", "a listing"} {
		for _, todo := range []string{"its event", "a listing"} {
			if stop == todo && stop == "a listing" {
				continue
			}
			t.Run("the stop by "+stop+", the todo by "+todo, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, rootEdit{field: "parent", before: liveParent})
				h.deliver(h.store(begunByPerson))
				h.admit()
				board := gapLogBoard{h.served, h.store(rootStep{}).Revision}
				h.w.dispatch, h.queue.client = board, board
				take := func(step rootStep, way string) {
					hint := h.store(step)
					if way == "a listing" {
						h.list(false)
					} else {
						h.deliver(hint)
					}
					h.admit()
				}
				take(editRoot, "a listing")
				if got := h.issue(); got.Parent != nil {
					t.Fatalf("premise: the listing left the root its parent: %+v", got)
				}
				take(stopFromAbove, stop)
				take(todoRoot, todo)
				h.list(false)
				h.admit()
				if got, root := h.end(), h.issue(); got.Ends != "runs" || root.ReadmittedSeq == 0 {
					t.Errorf("after a person's todo the root ends at\n%+v\n%+v\nwant it started again", got, root)
				}
			})
		}
	}
}

type refusedLogBoard struct{ *historyBoard }

func (b refusedLogBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if key == xpRoot {
		return dispatch.EventPage{}, &dispatch.Error{Status: http.StatusForbidden, Message: "the event range is refused"}
	}
	return b.historyBoard.EventsPage(ctx, key, after)
}

func (b refusedLogBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, key, after)
	return page.Events, err
}

func TestARootWhoseLogDispatchRefusesTakesEachStopAndThenAPersonsTodo(t *testing.T) {
	t.Parallel()
	linked := rootEdit{name: "a root with a parent", field: "title", before: liveParent, after: liveParent}
	bound := rootEdit{name: "a root that a task binds", field: "title", before: liveParent, after: liveParent, bound: true}
	for _, edit := range []rootEdit{renameOfAFreeRoot, linked, bound} {
		for name, stop := range map[string]rootStep{"a park": parkRoot, "the label removed": unlabelled, "a close without proof": otherClose,
			"a close with proof": provenClose, "a stop from above": stopFromAbove} {
			orders := []string{"its event", "a listing", "a restart"}
			if stop.stopFrom != "" {
				orders = orders[:1]
			}
			for _, order := range orders {
				t.Run(name+" by "+order+", "+edit.name, func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, edit)
					h.deliver(h.store(begunByPerson))
					h.admit()
					h.store(editRoot)
					board := refusedLogBoard{h.served}
					h.w.dispatch, h.queue.client = board, board
					take := func(hint intake.IssueHint) {
						switch order {
						case "its event":
							h.deliver(hint)
						case "a listing":
							h.list(false)
						default:
							h.restartOn(board)
						}
						h.admit()
					}
					take(h.store(stop))
					if got := h.end(); got.Ends != "stopped" {
						t.Fatalf("after %s the root ends at\n%+v\nwant it stopped", name, got)
					}
					if name == "a close with proof" {
						return
					}
					if name == "the label removed" {
						h.store(relabelled)
					}
					take(h.store(todoRoot))
					h.list(false)
					h.admit()
					if got := h.end(); got.Ends != "runs" {
						t.Errorf("after %s and a person's todo the root ends at\n%+v\nwant it to run", name, got)
					}
				})
			}
		}
	}
}
