package daemon

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *xpRig) exec(statement string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), statement, args...); err != nil {
		r.t.Fatal(err)
	}
}

var xpClosedAt = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

func (r *xpRig) daemonEvent(status string) intake.IssueHint {
	r.board.setStatus(xpRoot, status)
	payload := map[string]any{"key": xpRoot, "title": xpRoot, "status": status, "rank": "Y", "labels": []string{dispatch.LegionLabel},
		"resolved_repo": gcRepo, "changed": []string{"status"}, "parent": xpParent}
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
		payload["closed_at"] = xpClosedAt
		payload["close"] = map[string]string{"disposition": "verified", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}
	}
	return r.board.store(xpRoot, kind, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(xpRoot)}, payload)
}

func (r *xpRig) closeVerified() {
	r.t.Helper()
	r.exec(`update issues set phase = 'done', status = 'done', dispatch_status = 'done', closed_on_checks_at = $3, last_dispatch_seq = $2 where key = $1`,
		xpRoot, r.daemonEvent(record.DoneStatus).Revision, xpClosedAt)
	r.exec(`delete from slots where issue = $1`, xpRoot)
}

func (r *xpRig) startReadmittedArchitect(serving uint64) error {
	r.t.Helper()
	return r.w.checkArchitectProcessStart(r.t.Context(), supervise.Claim{Token: mustClaimToken(r.t, xpRoot, claim.RoleArchitect), Project: "legion",
		Tree: xpRoot, Issue: xpRoot, Role: claim.RoleArchitect, Generation: r.issue().Generation, ServingGeneration: serving, State: supervise.StateLaunching})
}

func (r *xpRig) linkUnread() {
	r.board.store(xpRoot, "issue.updated", gcPerson, map[string]any{"key": xpRoot, "title": xpRoot, "status": "todo", "rank": "Y",
		"labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"parent"}, "parent": "ACME-3"})
}

func (r *xpRig) labels(change string) {
	labels := []string{}
	if change == "added" {
		labels = []string{dispatch.LegionLabel}
	}
	r.board.store(xpRoot, "issue.updated", gcPerson, map[string]any{"key": xpRoot, "title": xpRoot, "status": "todo", "rank": "Y", "labels": labels,
		"resolved_repo": gcRepo, "changed": []string{"labels"}, "legion_label_change": change, "parent": xpParent})
}

type linkedRootLifecycleSnapshots struct {
	dispatch.TaskIssueClient
}

func (b linkedRootLifecycleSnapshots) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.TaskIssueClient.WorkflowSnapshot(ctx, key)
	if err == nil && key == xpRoot {
		snapshot.Lifecycle = &report.TaskLifecycle{Readmission: &report.TaskReadmission{}}
	}
	return snapshot, err
}

func TestALinkedRootsArchitectStartsAfterItsReadmission(t *testing.T) {
	t.Parallel()
	neverClosed := func(r *xpRig) { r.stop(r.notice(), false) }
	stopped := func(r *xpRig) {
		r.exec(`update issues set closed_on_checks_at = now() where key = $1`, xpRoot)
		neverClosed(r)
	}
	for _, tc := range []struct {
		name   string
		bound  bool
		before func(*xpRig)
		later  func(*xpRig)
		waits  bool
	}{
		{name: "reopened after its verified close", before: (*xpRig).closeVerified},
		{name: "resumed after a stop and an earlier verified close", before: stopped},
		{name: "linked to another issue after its todo", before: stopped, later: (*xpRig).linkUnread},
		{name: "bound by a parent task after its todo", before: stopped, later: func(r *xpRig) {
			r.linkUnread()
			r.board.issues[xpRoot].taskParent = true
		}, waits: true},
		{name: "bound by a parent task", bound: true, before: stopped, waits: true},
		{name: "resumed after a stop, with no verified close", before: neverClosed},
		{name: "bound by a parent task after its todo, with no verified close", before: neverClosed, later: func(r *xpRig) {
			r.linkUnread()
			r.board.issues[xpRoot].taskParent = true
		}},
		{name: "bound by a parent task, with no verified close", bound: true, before: neverClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newXPRig(t, xpShape{taskParent: tc.bound})
			r.w.taskIssues.client = linkedRootLifecycleSnapshots{r.w.taskIssues.client}
			tc.before(r)
			before := r.issue()
			r.read(r.todo())
			got := r.issue()
			if got.Readmitted() == nil || got.Generation != before.Generation+1 || got.Parent == nil || *got.Parent != xpParent {
				t.Fatalf("premise: the person's todo did not re-admit the linked root %s: %+v", xpRoot, got)
			}
			if tc.later != nil {
				tc.later(r)
			}
			switch err := r.startReadmittedArchitect(before.Generation); {
			case tc.waits && !errors.Is(err, supervise.ErrLaunchWaits):
				t.Fatalf("the architect's start = %v, want a launch wait", err)
			case !tc.waits && err != nil:
				t.Fatalf("the architect of a root of its own tree waits: %v", err)
			}
		})
	}
}

func TestAStopTheDaemonHasNotTakenHoldsTheRootsStartUntilALaterTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
		closed, arrives, unlabels bool
		walked                    bool
	}{
		{name: "the stop arrives late", closed: true, arrives: true},
		{name: "the stop never arrives", closed: true},
		{name: "no verified close, and the stop arrives late", arrives: true},
		{name: "no verified close, and the stop never arrives"},
		{name: "its label was taken off and set again, and neither event arrives", unlabels: true},
		{name: "the walk of the stop reached the root before its todo, and the stop never arrives", walked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newXPRig(t, xpShape{})
			if tc.closed {
				r.exec(`update issues set closed_on_checks_at = now() where key = $1`, xpRoot)
			}
			r.stop(r.notice(), false)
			serving := r.issue().Generation
			if tc.walked {
				r.exec(`insert into issue_stops_seen (issue, by_key, by_seq, seen_at) values ($1, $2, $3, now())
					on conflict (issue, by_key) do update set by_seq = excluded.by_seq`, xpRoot, xpStopped, xpBySeq+6)
			}
			r.read(r.todo())
			if err := r.startReadmittedArchitect(serving); err != nil {
				t.Fatalf("control: the architect waits with no later stop: %v", err)
			}
			stopper, names := xpStopped, "the stop by "+xpStopped
			var stop intake.IssueHint
			if tc.unlabels {
				stopper, names = xpRoot, "the removal of its legion label"
				r.labels("removed")
				r.labels("added")
			} else {
				stop = r.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": xpStopped, "by_seq": xpBySeq + 6, "cause": "backlog"})
			}
			if err := r.startReadmittedArchitect(serving); !errors.Is(err, supervise.ErrLaunchWaits) || !strings.Contains(err.Error(), names) {
				t.Fatalf("the architect's start under a stop that only Dispatch holds = %v, want a launch wait that names it", err)
			}
			if !tc.arrives {
				r.queue.retry(t.Context())
				r.settle()
				r.pass()
				if got := r.issue(); got.StoppedBy != stopper || r.slotted() {
					t.Fatalf("the refused start leaves %s stopped by %q, with a slot %t; want the stop of %s taken and the slot free", xpRoot, got.StoppedBy, r.slotted(), stopper)
				}
			} else {
				r.read(stop)
				if got := r.issue(); got.StoppedBy != xpStopped {
					t.Fatalf("premise: the stop that arrived did not hold %s: %+v", xpRoot, got)
				}
				if err := r.startReadmittedArchitect(serving); !errors.Is(err, supervise.ErrLaunchWaits) {
					t.Fatalf("the architect's start under the stop = %v, want a launch wait", err)
				}
			}
			later := r.todo()
			r.read(later)
			got := r.issue()
			if got.StoppedBy != "" || got.Readmitted() == nil || got.Readmitted().Seq != later.Revision {
				t.Fatalf("the person's later todo at %d left %s at generation %d, re-admitted %+v, stopped by %q", later.Revision, xpRoot, got.Generation,
					got.Readmitted(), got.StoppedBy)
			}
			if err := r.startReadmittedArchitect(serving); err != nil {
				t.Fatalf("the architect waits after the person's later todo: %v", err)
			}
		})
	}
}

type silentBoard struct {
	*xpBoard
	root, log atomic.Bool
}

var errDispatchSilent = &dispatch.TransientError{Err: errors.New("Dispatch did not answer")}

func (b *silentBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if b.root.Load() {
		return dispatch.WorkflowSnapshot{}, errDispatchSilent
	}
	return b.xpBoard.WorkflowSnapshot(ctx, key)
}

func (b *silentBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if b.log.Load() {
		return dispatch.EventPage{}, errDispatchSilent
	}
	return b.xpBoard.EventsPage(ctx, key, after)
}

func TestAReadmittedRootsStartWaitsWhileDispatchIsSilentAndIsTriedAgain(t *testing.T) {
	t.Parallel()
	for name, silent := range map[string]func(*silentBoard) *atomic.Bool{
		"no answer to the read of the root":       func(b *silentBoard) *atomic.Bool { return &b.root },
		"no answer to the read of the root's log": func(b *silentBoard) *atomic.Bool { return &b.log },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newXPRig(t, xpShape{})
			r.stop(r.notice(), false)
			serving := r.issue().Generation
			r.read(r.todo())
			r.linkUnread()
			board := &silentBoard{xpBoard: r.board}
			r.w.dispatch, r.queue.client = board, board
			unanswered := silent(board)
			unanswered.Store(true)

			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			clock := microClock()
			const probe = 7 * time.Second
			sup.deps.Clock, sup.deps.CheckProcessStart, sup.deps.Timeouts.Probe = clock, r.w.checkArchitectProcessStart, probe
			token := mustClaimToken(t, xpRoot, claim.RoleArchitect)
			machine, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: xpRoot, Issue: xpRoot,
				Role: claim.RoleArchitect, Generation: r.issue().Generation, ServingGeneration: serving, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			starts := func() int { return len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")) }
			waits := func(when string) {
				t.Helper()
				if got := machine.Claim(); starts() != 0 || got.State != supervise.StateLaunching || got.Budgets != (supervise.Budgets{}) {
					t.Fatalf("%s: %d starts, the claim is %s with budgets %+v, want none, launching and nothing charged", when, starts(), got.State, got.Budgets)
				}
			}
			if err := machine.Handle(t.Context(), supervise.RequestSpawn{Claim: token}); !errors.Is(err, supervise.ErrLaunchWaits) || !errors.Is(err, errDispatchSilent) {
				t.Fatalf("the start while Dispatch is silent = %v, want a launch wait that names the read", err)
			}
			waits("the first try")
			if fired := clock.fire(probe); fired != 1 {
				t.Fatalf("%d tries are due after the first, want 1", fired)
			}
			testwait.Eventually(t, "the second try to wait again", func() bool { live, total := clock.armed(probe); return live == 1 && total == 2 })
			waits("the second try")
			unanswered.Store(false)
			clock.fire(probe)
			testwait.Eventually(t, "the architect to start once Dispatch answers", func() bool { return starts() == 1 })
		})
	}
}

func TestALinkOfARunningRootTellsItsParentOnce(t *testing.T) {
	t.Parallel()
	for name, listed := range map[string]bool{"the link delivered first": false, "a listing first": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tellsItsParentOnce(t, listed)
		})
	}
}

func tellsItsParentOnce(t *testing.T, listed bool) {
	const parent = "LEGION-541"
	r := newXPRig(t, xpShape{})
	recordOutboxWrites(t, r.pool)
	putOutboxIssue(t, r.pool, record.NewStore(), record.Issue{Key: parent, Tree: parent, Project: "LEGION", Title: parent, Repo: gcRepo, DefaultBranch: "main",
		GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1, HandedOver: true})
	r.exec(`insert into slots (issue, index, admitted_at) values ($1, 1, now())`, parent)
	for _, tree := range []string{parent, xpRoot} {
		if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", tree) }); err != nil {
			t.Fatal(err)
		}
	}
	r.board.put(parent, "in_progress", "", true)
	before := r.issue()
	stage := func(name string) {
		t.Helper()
		want := before
		got, told := r.issue(), outboxWrites(t, r.pool, xpRoot, record.OutboxKindReparentSeed)
		want.Parent, want.ToldParent, want.RowVersion, want.PrioritySeq = record.ParentOf(parent), parent, got.RowVersion, got.PrioritySeq
		if told != 1 || !reflect.DeepEqual(got, want) {
			t.Errorf("after %s, %d reads of the new parent are queued, want 1, and the record is\n%+v\nwant\n%+v", name, told, got, want)
		}
	}
	list := func() {
		t.Helper()
		rows, err := r.board.ListIssues(t.Context(), "LEGION", []string{"in_progress", "todo"})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.w.reconcileTaskAdmission(t.Context(), rows, false); err != nil {
			t.Fatal(err)
		}
		(&gcRig{t: t, queue: r.queue}).settle()
	}
	r.board.mu.Lock()
	r.board.issues[xpRoot].parent = parent
	r.board.mu.Unlock()
	link := r.board.store(xpRoot, "issue.updated", gcPerson, map[string]any{"key": xpRoot, "title": xpRoot, "status": "in_progress", "rank": "Y",
		"labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"parent"}, "parent": parent})
	link.Lifecycle, link.ParentChanged = false, true
	if listed {
		list()
		stage("a listing before the delivery of the link")
	}
	r.read(link)
	stage("the delivery of the link")
	r.read(link)
	stage("a second delivery of the link")
	list()
	stage("a listing")
	queue, err := newTaskIssueQueue(r.w, r.board, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = r.w.life, r.w.handlers
	r.w.taskIssues, r.queue = queue, queue
	r.read(link)
	list()
	stage("a restart, a third delivery and a listing")
}

func TestTheControllersTodoReopensAVerifiedCloseOnlyStraightFromDone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		steps                 []rootStep
		ends                  string
		closeUnreadWhereBound bool
	}{
		{"straight from done", []rootStep{provenClose, controlTodo, editRoot}, "runs", false},
		{"straight from done, after the edit", []rootStep{provenClose, editRoot, controlTodo}, "runs", false},
		{"after a person's park", []rootStep{provenClose, parkRoot, controlTodo, editRoot}, "stopped", false},
		{"after the controller's own park", []rootStep{provenClose, {status: "backlog", session: "ses_controller", role: "controller"}, controlTodo, editRoot}, "stopped", false},
		{"after a person's in_progress", []rootStep{provenClose, begunByPerson, controlTodo, editRoot}, "stopped", true},
		{"after a session's in_progress", []rootStep{provenClose, begunBySome, controlTodo, editRoot}, "stopped", true},
	} {
		for _, edit := range slices.Concat([]rootEdit{renameOfAFreeRoot}, linkEdits, taskEdits) {
			t.Run(tc.name+", "+edit.name, func(t *testing.T) {
				t.Parallel()
				for _, order := range []string{"in order", "late", "late, after a listing", "by a listing after each step", "only by listings"} {
					if tc.closeUnreadWhereBound && (edit.binds || edit.bound) && order != "in order" {
						continue
					}
					if got := endOfHistory(t, edit, rootHistory{steps: tc.steps}, order); got.Ends != tc.ends || got.ClosedOnChecks && got.Generation == 1 != (tc.ends == "stopped") || got.Failing != "" {
						t.Errorf("read %s, the root ends at\n%+v\nwant it %s", order, got, tc.ends)
					}
				}
			})
		}
	}
}

func TestAParkedRootWhoseParentAPersonTakesAwayStartsOnTheNextTodo(t *testing.T) {
	t.Parallel()
	for _, parent := range []struct{ name, key string }{
		{"in another project", xpParent},
		{"in our project with a live tree", liveParent},
		{"in our project that Legion does not run", idleParent},
	} {
		for name, read := range map[string]func(*historyRig){
			"in order": func(h *historyRig) {
				h.deliver(h.store(editRoot))
				h.admit()
				h.deliver(h.store(todoRoot))
			},
			"the removal after the todo": func(h *historyRig) {
				removal, todo := h.store(editRoot), h.store(todoRoot)
				h.deliver(todo)
				h.admit()
				h.deliver(removal)
			},
			"the removal seen only by a listing": func(h *historyRig) {
				h.store(editRoot)
				h.list(false)
				h.admit()
				h.deliver(h.store(todoRoot))
			},
			"the removal never seen": func(h *historyRig) {
				h.store(editRoot)
				h.deliver(h.store(todoRoot))
			},
			"both seen only by a listing": func(h *historyRig) {
				h.storeAll([]rootStep{editRoot, todoRoot})
			},
		} {
			t.Run("a parent "+parent.name+", "+name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, rootEdit{field: "parent", before: parent.key})
				h.deliver(h.store(parkRoot))
				h.admit()
				if got := h.end(); got.Ends != "stopped" || got.StoppedBy != xpRoot {
					t.Fatalf("premise: the park leaves the root at\n%+v", got)
				}
				read(h)
				h.list(false)
				h.admit()
				got, kept := h.end(), h.issue().Parent
				if got.Ends != "runs" || got.Start != "starts" || got.Generation != 2 || got.Failing != "" || kept != nil {
					t.Errorf("the root ends at\n%+v\nunder %q, want it started once more with no parent", got, intake.ParentKey(kept))
				}
			})
		}
	}
}
