package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const middleParent = "LEGION-547"

var liveParentLeaves = map[string]func(*historyRig) intake.IssueHint{
	"is parked": func(h *historyRig) intake.IssueHint {
		return h.storeLiveParent("issue.updated", "backlog", true, map[string]any{"changed": []string{"status"}})
	},
	"is closed": func(h *historyRig) intake.IssueHint {
		return h.storeLiveParent("issue.closed", record.DoneStatus, true, map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC),
			"close": map[string]any{"disposition": "cancelled", "request_id": nil, "reason": "The work is not wanted."}})
	},
	"loses its label": func(h *historyRig) intake.IssueHint {
		return h.storeLiveParent("issue.updated", "in_progress", false, map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"})
	},
}

func firstSeenUnder(t *testing.T, parent string) *historyRig {
	t.Helper()
	h := historyRigOf(t, rootEdit{name: "a rename", field: "title", before: parent, after: parent}, xpShape{unrecorded: true})
	putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: middleParent, Tree: liveParent, Project: "LEGION", Title: middleParent, Repo: gcRepo,
		DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", LastDispatchSeq: 1, Parent: record.ParentOf(liveParent)})
	h.board.put(middleParent, "in_progress", liveParent, false)
	return h
}

func (h *historyRig) listTwice() {
	h.t.Helper()
	for range 2 {
		h.list(false)
		h.admit()
		h.deliver()
	}
}

func (h *historyRig) runsAlone() error {
	h.t.Helper()
	got := readIssue(h.t, h.pool, xpRoot)
	switch {
	case got == nil:
		return errors.New("the daemon has no record of it")
	case !claim.IsTreeRoot(got.Key, got.Tree) || got.StoppedBy != "" || !h.slotted():
		return fmt.Errorf("it is in the tree of %s, stopped by %q at %d, phase %s, status %s, with a slot %t", got.Tree, got.StoppedBy, got.StopSeq, got.Phase, got.Status, h.slotted())
	case len(h.broken) != 0 || len(h.failing) != 0:
		return fmt.Errorf("failed passes %q, failing events %q", h.broken, h.failing)
	}
	return nil
}

var readsOfAFirstSight = map[string]func(*historyRig, intake.IssueHint){
	"a restart shows it":        func(h *historyRig, _ intake.IssueHint) { h.restart(); h.admit() },
	"a listing shows it":        func(h *historyRig, _ intake.IssueHint) { h.list(false); h.admit() },
	"its event is read":         func(h *historyRig, todo intake.IssueHint) { h.deliver(todo); h.admit() },
	"a restart, then its event": func(h *historyRig, todo intake.IssueHint) { h.restart(); h.deliver(todo); h.admit() },
}

func eachFirstSight(t *testing.T, test func(*testing.T, *historyRig, func(*historyRig) intake.IssueHint, rootStep, func(*historyRig, intake.IssueHint))) {
	for state, leave := range liveParentLeaves {
		for _, parent := range []string{liveParent, middleParent} {
			for who, todo := range map[string]rootStep{"a person": todoRoot, "a session": sessionTodo} {
				for order, read := range readsOfAFirstSight {
					t.Run(fmt.Sprintf("%s %s, %s sets todo under %s, %s", liveParent, state, who, parent, order), func(t *testing.T) {
						t.Parallel()
						test(t, firstSeenUnder(t, parent), leave, todo, read)
					})
				}
			}
		}
	}
}

func TestATodoNewerThanTheStopAboveItStarts(t *testing.T) {
	t.Parallel()
	eachFirstSight(t, func(t *testing.T, h *historyRig, leave func(*historyRig) intake.IssueHint, todo rootStep, read func(*historyRig, intake.IssueHint)) {
		left := leave(h)
		h.store(stopFromAbove)
		read(h, h.store(todo))
		h.deliver(left)
		h.listTwice()
		if err := h.runsAlone(); err != nil {
			t.Errorf("a todo after the stop does not start the issue: %v", err)
		}
	})
}

func TestAStopNoticeOlderThanTheTodoThatStartedTheIssueStopsNothing(t *testing.T) {
	t.Parallel()
	for state, leave := range liveParentLeaves {
		for _, parent := range []string{liveParent, middleParent} {
			t.Run(fmt.Sprintf("%s %s above %s", liveParent, state, parent), func(t *testing.T) {
				t.Parallel()
				h := firstSeenUnder(t, parent)
				h.deliver(leave(h))
				notice := h.store(stopFromAbove)
				h.deliver(h.store(todoRoot))
				h.listTwice()
				if err := h.runsAlone(); err != nil {
					t.Fatalf("a todo after the stop does not start the issue: %v", err)
				}
				h.deliver(notice)
				h.listTwice()
				if err := h.runsAlone(); err != nil {
					t.Errorf("a stop older than the todo, read after the start, ends the issue: %v", err)
				}
			})
		}
	}
}

func TestATodoOlderThanTheStopAboveItStartsNothingUntilTheNextTodo(t *testing.T) {
	t.Parallel()
	eachFirstSight(t, func(t *testing.T, h *historyRig, leave func(*historyRig) intake.IssueHint, todo rootStep, read func(*historyRig, intake.IssueHint)) {
		set := h.store(todo)
		left := leave(h)
		h.store(stopFromAbove)
		read(h, set)
		h.deliver(left)
		h.listTwice()
		if h.slotted() {
			t.Errorf("the issue starts over a stop newer than its todo: %+v", h.issue())
		}
		h.deliver(h.store(parkRoot))
		h.deliver(h.store(todoRoot))
		h.listTwice()
		if err := h.runsAlone(); err != nil {
			t.Errorf("a person's next todo does not start the issue: %v", err)
		}
	})
}

func TestAPersonsNextTodoStartsAChildWhoseTreeEnded(t *testing.T) {
	t.Parallel()
	for state, leave := range liveParentLeaves {
		for order, read := range map[string]func(*historyRig){
			"its events are read before the stop above": func(h *historyRig) {
				left := leave(h)
				h.deliver(h.store(stopFromAbove), h.store(parkRoot), h.store(todoRoot))
				h.admit()
				h.deliver(left)
			},
			"only restarts show its events": func(h *historyRig) {
				leave(h)
				h.store(stopFromAbove)
				h.restart()
				h.admit()
				h.store(parkRoot)
				h.store(todoRoot)
				h.restart()
				h.admit()
			},
			"one restart shows all of them": func(h *historyRig) {
				leave(h)
				h.store(stopFromAbove)
				h.store(parkRoot)
				h.store(todoRoot)
				h.restart()
				h.admit()
			},
		} {
			t.Run(fmt.Sprintf("%s %s, %s", liveParent, state, order), func(t *testing.T) {
				t.Parallel()
				h := firstSeenUnder(t, liveParent)
				h.deliver(h.store(todoRoot))
				h.listTwice()
				if got := h.issue(); got.Tree != liveParent || got.StoppedBy != "" {
					t.Fatalf("before the stop the child is in the tree of %s, stopped by %q, want it live in the tree of %s", got.Tree, got.StoppedBy, liveParent)
				}
				read(h)
				h.listTwice()
				if err := h.runsAlone(); err != nil {
					t.Errorf("a person's next todo does not start the child: %v", err)
				}
			})
		}
	}
}

func TestAnIssueBelowANewerStopHasItsLogReadOncePerChange(t *testing.T) {
	t.Parallel()
	h := firstSeenUnder(t, liveParent)
	h.store(todoRoot)
	left := liveParentLeaves["is parked"](h)
	h.store(stopFromAbove)
	h.deliver(left)
	h.listTwice()
	reads := func() int64 {
		before := h.served.reads.Load()
		h.list(false)
		return h.served.reads.Load() - before
	}
	unchanged := reads()
	h.store(editRoot)
	if first, again := reads(), reads(); unchanged != 0 || first != 1 || again != 0 {
		t.Errorf("listings with nothing changed, after a rename and once more read the log %d, %d and %d times, want 0, 1 and 0", unchanged, first, again)
	}
}

type parentUnreadable struct {
	*historyBoard
	until *bool
}

func (b parentUnreadable) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if key == liveParent && !*b.until {
		return dispatch.WorkflowSnapshot{}, &dispatch.TransientError{Err: errors.New("Dispatch does not answer for this issue")}
	}
	return b.historyBoard.WorkflowSnapshot(ctx, key)
}

func TestATodoBelowAStopThatCannotBeReadWaitsForTheTimedRetry(t *testing.T) {
	t.Parallel()
	for order, read := range map[string]func(*historyRig, intake.IssueHint){
		"a listing shows it": func(h *historyRig, _ intake.IssueHint) {
			rows, err := h.board.ListIssues(h.t.Context(), "LEGION", nil)
			if err != nil {
				h.t.Fatal(err)
			}
			if err := h.w.reconcileTaskAdmission(h.t.Context(), rows, false); err != nil {
				h.t.Fatal(err)
			}
		},
		"its event is read": func(h *historyRig, todo intake.IssueHint) {
			taken := make(chan error, 1)
			if !h.queue.offer(h.t.Context(), todo, func(err error) { taken <- err }) {
				h.t.Fatal("the issue worker refused the todo")
			}
			if err := <-taken; err != nil {
				h.t.Fatal(err)
			}
			h.w.reconcileOwed(h.t.Context())
		},
	} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			h := firstSeenUnder(t, liveParent)
			answers := false
			h.queue.client = parentUnreadable{h.served, &answers}
			left := liveParentLeaves["is parked"](h)
			read(h, h.store(todoRoot))
			(&gcRig{t: t, queue: h.queue}).settle()
			if h.w.owesIssueReconcile() || !h.queue.owesRetry() {
				t.Errorf("after a pass that could not take the stop, the next pass is owed at once %t and by the timed retry %t, want the timed retry alone",
					h.w.owesIssueReconcile(), h.queue.owesRetry())
			}
			if h.slotted() {
				t.Error("the issue starts before the stop above it is read")
			}
			answers = true
			h.deliver(left)
			h.listTwice()
			if err := h.runsAlone(); err != nil {
				t.Errorf("once Dispatch answers, the todo does not start the issue: %v", err)
			}
		})
	}
}
