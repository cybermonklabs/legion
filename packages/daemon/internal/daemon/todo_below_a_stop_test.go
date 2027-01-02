package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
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

func (h *historyRig) storeStopNotice() intake.IssueHint {
	h.t.Helper()
	return h.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": liveParent, "by_seq": h.board.revision(liveParent), "cause": "backlog"})
}

func (h *historyRig) listing() []dispatch.IssueSummary {
	h.t.Helper()
	rows, err := h.board.ListIssues(h.t.Context(), "LEGION", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func (h *historyRig) admitListed(rows []dispatch.IssueSummary) {
	h.t.Helper()
	if err := h.w.reconcileTaskAdmission(h.t.Context(), rows, false); err != nil {
		h.t.Fatal(err)
	}
	h.settle()
	h.admit()
}

func (h *historyRig) recoverItsRepository() {
	h.t.Helper()
	rows := h.listing()
	h.w.consumers = bootClaimConsumers(h.t, h.pool)
	scope := recoveredOn(map[string]bool{strings.ToLower(gcRepo): true}, map[string]string{}, rows)
	if _, _, err := h.w.reconcileListingWithOptions(h.t.Context(), rows, func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool {
		_, in := scope(records, summary)
		return in
	}, listingOptions{repositoryRecovery: true}); err != nil {
		h.t.Fatal(err)
	}
	h.settle()
	h.admit()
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
	"its repository recovers":   func(h *historyRig, _ intake.IssueHint) { h.recoverItsRepository() },
}

type firstSight struct {
	state, parent string
	todo          rootStep
	order         string
}

func (s firstSight) test(t *testing.T, test func(*testing.T, *historyRig)) {
	who := "a person"
	if s.todo.session != "" {
		who = "a session"
	}
	t.Run(fmt.Sprintf("%s %s, %s sets todo under %s, %s", liveParent, s.state, who, s.parent, s.order), func(t *testing.T) {
		t.Parallel()
		test(t, firstSeenUnder(t, s.parent))
	})
}

func TestATodoNewerThanTheStopAboveItStarts(t *testing.T) {
	t.Parallel()
	for _, sight := range []firstSight{
		{"is parked", liveParent, sessionTodo, "a listing shows it"},
		{"is parked", liveParent, sessionTodo, "a restart shows it"},
		{"is parked", liveParent, sessionTodo, "its event is read"},
		{"is parked", liveParent, todoRoot, "a restart, then its event"},
		{"is parked", liveParent, sessionTodo, "its repository recovers"},
		{"is parked", middleParent, sessionTodo, "its event is read"},
		{"is closed", liveParent, sessionTodo, "a listing shows it"},
		{"loses its label", liveParent, sessionTodo, "its event is read"},
	} {
		sight.test(t, func(t *testing.T, h *historyRig) {
			left := liveParentLeaves[sight.state](h)
			notice := h.storeStopNotice()
			readsOfAFirstSight[sight.order](h, h.store(sight.todo))
			h.deliver(left)
			h.listTwice()
			if err := h.runsAlone(); err != nil {
				t.Fatalf("a todo after the stop does not start the issue: %v", err)
			}
			h.deliver(notice)
			h.listTwice()
			if err := h.runsAlone(); err != nil {
				t.Errorf("the notice of that stop, read after the start, ends the issue: %v", err)
			}
		})
	}
}

func TestTheLateNoticeOfAStopLeavesAChildOfTheParentThatCameBack(t *testing.T) {
	t.Parallel()
	h := firstSeenUnder(t, liveParent)
	left := liveParentLeaves["is parked"](h)
	notice := h.storeStopNotice()
	h.deliver(left, h.storeLiveParent("issue.updated", "todo", true, map[string]any{"changed": []string{"status"}}))
	h.admit()
	h.deliver(h.store(todoRoot))
	h.listTwice()
	h.deliver(notice)
	h.listTwice()
	if got := h.issue(); got.Tree != liveParent || got.StoppedBy != "" || !record.InWorkflow(got) {
		t.Errorf("after the notice of a stop older than its todo the child is in the tree of %s, stopped by %q, phase %s, want it live in the tree of %s",
			got.Tree, got.StoppedBy, got.Phase, liveParent)
	}
}

func TestTheLateNoticeOfAStopLeavesAnIssueThatALaterLabelStarts(t *testing.T) {
	t.Parallel()
	h := firstSeenUnder(t, liveParent)
	h.labeled, h.status = false, "backlog"
	set := h.store(todoRoot)
	left := liveParentLeaves["is parked"](h)
	notice := h.storeStopNotice()
	h.store(relabelled)
	h.deliver(set, left)
	h.listTwice()
	if err := h.runsAlone(); err != nil {
		t.Fatalf("a label after the stop does not start the issue: %v", err)
	}
	h.deliver(notice)
	h.listTwice()
	if err := h.runsAlone(); err != nil {
		t.Errorf("the notice of that stop, read after the start, ends the issue: %v", err)
	}
}

func TestATodoOlderThanTheStopAboveItStartsNothingUntilTheNextTodo(t *testing.T) {
	t.Parallel()
	for _, sight := range []struct {
		firstSight
		before, after []rootStep
	}{
		{firstSight: firstSight{"is parked", liveParent, sessionTodo, "a listing shows it"}},
		{firstSight: firstSight{"is closed", middleParent, todoRoot, "a listing shows it"}},
		{firstSight: firstSight{"is parked", liveParent, todoRoot, "a listing shows it"}, after: []rootStep{unlabelled, relabelled}},
		{firstSight: firstSight{"is closed", liveParent, todoRoot, "a listing shows it"},
			before: []rootStep{{status: record.DoneStatus, closes: true, unverified: true, unlabels: true}}, after: []rootStep{relabelled}},
	} {
		sight.test(t, func(t *testing.T, h *historyRig) {
			h.storeAll(sight.before)
			set := h.store(sight.todo)
			left := liveParentLeaves[sight.state](h)
			h.storeStopNotice()
			h.storeAll(sight.after)
			readsOfAFirstSight[sight.order](h, set)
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
}

func TestAStopTakenBeforeTheIssueIsRecordedHoldsItsOlderTodo(t *testing.T) {
	t.Parallel()
	parkAbove := func(h *historyRig) []intake.IssueHint {
		return []intake.IssueHint{liveParentLeaves["is parked"](h), h.storeStopNotice()}
	}
	for name, show := range map[string]func(*historyRig){
		"the parent comes back": func(h *historyRig) {
			h.deliver(parkAbove(h)...)
			h.deliver(h.storeLiveParent("issue.updated", "todo", true, map[string]any{"changed": []string{"status"}}))
			h.admit()
		},
		"the issue leaves its parent": func(h *historyRig) {
			h.deliver(parkAbove(h)...)
			h.edit = rootEdit{name: "its parent is taken off", field: "parent", before: liveParent}
			h.deliver(h.store(editRoot))
			h.admit()
		},
		"a listing read before the stop is applied after it": func(h *historyRig) {
			rows := h.listing()
			h.deliver(parkAbove(h)...)
			h.admitListed(rows)
		},
		"the stop is taken while a listing is applied": func(h *historyRig) {
			const before = "LEGION-543"
			h.board.put(before, "todo", idleParent, true)
			h.board.mu.Lock()
			h.board.onEventsOf = before
			h.board.onEvents = func() {
				for _, hint := range parkAbove(h) {
					taken := make(chan error, 1)
					if !h.queue.offer(h.t.Context(), hint, func(err error) { taken <- err }) {
						h.t.Error("the issue worker refused the stop")
					} else if err := <-taken; err != nil {
						h.t.Error(err)
					}
				}
			}
			h.board.mu.Unlock()
			h.admitListed(h.listing())
			if h.board.onEvents != nil {
				h.t.Error("the listing was applied without the stop in between")
			}
		},
		"its repository recovers": func(h *historyRig) {
			h.deliver(parkAbove(h)...)
			h.recoverItsRepository()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := firstSeenUnder(t, liveParent)
			h.store(todoRoot)
			show(h)
			h.listTwice()
			if got := readIssue(t, h.pool, xpRoot); got != nil {
				t.Fatalf("a todo older than the stop starts the issue: tree %s, phase %s, status %s, stopped by %q, with a slot %t",
					got.Tree, got.Phase, got.Status, got.StoppedBy, h.slotted())
			}
			h.deliver(h.store(parkRoot))
			h.deliver(h.store(todoRoot))
			h.listTwice()
			if got := readIssue(t, h.pool, xpRoot); got == nil || got.StoppedBy != "" || !record.InWorkflow(*got) || got.Tree == xpRoot && !h.slotted() {
				t.Errorf("a person's next todo does not start the issue: %+v", got)
			}
		})
	}
}

func TestAPersonsNextTodoStartsAChildWhoseTreeEnded(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]func(*historyRig){
		"its park and todo are read before the park above": func(h *historyRig) {
			left := liveParentLeaves["is parked"](h)
			h.deliver(h.storeStopNotice(), h.store(parkRoot), h.store(todoRoot))
			h.admit()
			h.deliver(left)
		},
		"a restart shows them after the close above": func(h *historyRig) {
			liveParentLeaves["is closed"](h)
			h.storeStopNotice()
			h.store(parkRoot)
			h.store(todoRoot)
			h.restart()
			h.admit()
		},
	} {
		t.Run(name, func(t *testing.T) {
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

func TestTheControllersTodoStartsAChildThatWasStoppedWithItsParent(t *testing.T) {
	t.Parallel()
	for name, readEach := range map[string]bool{"a restart after each part": true, "one restart": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := firstSeenUnder(t, liveParent)
			h.board.mu.Lock()
			h.board.issues[xpRoot].taskParent = true
			h.board.mu.Unlock()
			h.deliver(h.store(todoRoot))
			h.listTwice()
			h.deliver(h.store(begunByPerson))
			recordtest.Seed(t, h.pool, h.issue(), phase.Implementing)
			h.exec(`update issues set status = 'in_progress' where key = $1`, xpRoot)
			if got := h.issue(); got.Tree != liveParent || got.StoppedBy != "" || got.Status != "in_progress" {
				t.Fatalf("before the stop the child stands at %+v, want it at work in the tree of %s", h.end(), liveParent)
			}
			for _, part := range []func(){
				func() { h.store(sessionTodo); liveParentLeaves["is closed"](h); h.storeStopNotice() },
				func() { h.store(begunByPerson) },
				func() { h.store(controlTodo) },
			} {
				part()
				if readEach {
					h.restart()
				}
			}
			h.restart()
			h.listTwice()
			if err := h.runsAlone(); err != nil {
				t.Errorf("the controller's todo does not start the child: %v", err)
			}
		})
	}
}

func TestATodoReopensAClosedChildWhoseParentWasParkedUnseen(t *testing.T) {
	t.Parallel()
	back := func(h *historyRig) intake.IssueHint {
		return h.storeLiveParent("issue.updated", "todo", true, map[string]any{"changed": []string{"status"}})
	}
	for name, parent := range map[string]func(*historyRig, func()){
		"the park is read after the todo": func(h *historyRig, reopen func()) {
			park := liveParentLeaves["is parked"](h)
			reopen()
			h.deliver(park)
		},
		"the parent is set to todo after it": func(h *historyRig, reopen func()) {
			liveParentLeaves["is parked"](h)
			reopen()
			h.deliver(back(h))
		},
		"an edit of the parent is read while the child works": func(h *historyRig, reopen func()) {
			liveParentLeaves["is parked"](h)
			back(h)
			reopen()
			h.deliver(h.storeLiveParent("issue.updated", "todo", true, map[string]any{"changed": []string{"title"}}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := firstSeenUnder(t, liveParent)
			h.deliver(h.store(todoRoot))
			h.listTwice()
			h.deliver(h.store(otherClose))
			h.admit()
			if got := h.issue(); got.Tree != liveParent || got.StoppedBy != "" || got.Status != record.DoneStatus {
				t.Fatalf("before the park the child stands at %+v, want it closed in the tree of %s", h.end(), liveParent)
			}
			parent(h, func() {
				h.deliver(h.store(todoRoot))
				h.admit()
			})
			h.listTwice()
			if got := h.issue(); got.StoppedBy != "" || !record.InWorkflow(got) || len(h.failing) != 0 {
				t.Errorf("after its todo the child stands at %+v, stopped by %q, with failing events %q; want it at work", h.end(), got.StoppedBy, h.failing)
			}
		})
	}
}

func TestAnIssueBelowANewerStopHasItsLogReadOncePerChange(t *testing.T) {
	t.Parallel()
	h := firstSeenUnder(t, liveParent)
	h.store(todoRoot)
	left := liveParentLeaves["is parked"](h)
	h.storeStopNotice()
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

func TestATodoOfAHeldChildHasTheDaemonReadTheParentThatLeft(t *testing.T) {
	t.Parallel()
	for name, labeled := range map[string]bool{"with its own label it starts alone": true, "without a label it starts with its parent": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := firstSeenUnder(t, liveParent)
			h.labeled = labeled
			h.board.mu.Lock()
			h.board.issues[xpRoot].labeled = labeled
			h.board.mu.Unlock()
			putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: xpRoot, Tree: liveParent, Project: "LEGION", Title: xpRoot, Repo: gcRepo,
				DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "Y", LastDispatchSeq: h.board.revision(xpRoot), Parent: record.ParentOf(liveParent), HandedOver: labeled})
			liveParentLeaves["is parked"](h)
			h.deliver(h.storeStopNotice())
			h.deliver(h.store(todoRoot))
			h.admit()
			if above := readIssue(t, h.pool, liveParent); above.StoppedBy != liveParent || h.w.owesIssueReconcile() || h.queue.owesRetry() {
				t.Fatalf("the parent, whose park no event brought, is stopped by %q, with a read owed at once %t and by the timed retry %t; want it stopped by its own park and no read owed",
					above.StoppedBy, h.w.owesIssueReconcile(), h.queue.owesRetry())
			}
			if labeled {
				if err := h.runsAlone(); err != nil {
					t.Errorf("the todo does not start the child: %v", err)
				}
				return
			}
			if got := h.issue(); got.Phase != phase.Done || got.Generation != 1 {
				t.Errorf("the child runs in the tree of its parked parent: phase %s, generation %d", got.Phase, got.Generation)
			}
			back := h.storeLiveParent("issue.updated", "todo", true, map[string]any{"changed": []string{"status"}})
			back.Lifecycle = true
			h.deliver(back)
			h.listTwice()
			if got := h.issue(); got.Phase != phase.Admitted || got.Generation != 2 || got.Tree != liveParent || got.StoppedBy != "" {
				t.Errorf("once its parent is set to todo the child is in the tree of %s, stopped by %q, phase %s, generation %d; want it started there at generation 2",
					got.Tree, got.StoppedBy, got.Phase, got.Generation)
			}
		})
	}
}
