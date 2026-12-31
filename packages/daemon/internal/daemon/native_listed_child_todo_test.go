package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// listedTodoRig is the native route (taskSynchronize): writeRoot runs in its slot, and its child
// writeChild, which the root's stop left done at generation 1, has a todo at sequence 2 in its
// Dispatch event log, written by mover. The issue worker's lifecycle handlers are admission's.
type listedTodoRig struct {
	t     *testing.T
	w     *workflowRuntime
	queue *taskIssueQueue
	todo  dispatch.WorkflowSnapshot
}

func newListedTodoRig(t *testing.T, mover dispatch.Actor, fields map[string]any) listedTodoRig {
	t.Helper()
	fields["parent"], fields["rank"], fields["labels"] = writeRoot, "B", []string{}
	todo := nativeStatusMove(writeChild, 2, mover, "todo", fields)
	w, _, _ := writeBoard(t, "todo", 2, []json.RawMessage{todo}, nil)
	parent := writeRoot
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Parent: &parent, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "in_progress", Rank: "B",
		LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := records.MarkStopped(ctx, tx, []string{writeChild}, writeRoot); err != nil {
			return err
		}
		// The child applied its log through 1, its notice of writeRoot's stop, which holds it there.
		_, err := records.HoldStopSeq(ctx, tx, writeChild, writeRoot, 1)
		return err
	})
	snapshot := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Status: "todo", Revision: 2,
		Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}}
	queue, err := newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: snapshot},
		func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready, queue.lifecycleHandlers = life, make(chan struct{}), admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life
	return listedTodoRig{t: t, w: w, queue: queue, todo: snapshot}
}

// listed is the native listing (reconcileIssues, reconcileTaskAdmission) of the child at the todo's
// sequence, then the owed admission pass that applies the listing admission retained.
func (r listedTodoRig) listed() {
	r.t.Helper()
	under := writeRoot
	summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B",
		Parent: &under, LastSeq: 2}
	if err := r.w.reconcileTaskAdmission(r.t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
		r.t.Fatalf("the listing of %s at sequence 2: %v", writeChild, err)
	}
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), "listed-todo-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatalf("the admission pass after the listing of %s: %v", writeChild, err)
	}
}

// todoEvent is the person's todo of the child, delivered to the issue worker as its own event.
func (r listedTodoRig) todoEvent() {
	r.t.Helper()
	if _, err := r.queue.applyLifecycle(r.t.Context(), r.todo, nativeLifecycleHint(writeChild, 2), r.queue.work.dispatch.IssueEvent); err != nil {
		r.t.Fatalf("the person's todo of %s: %v", writeChild, err)
	}
}

// TestAStoppedChildsOwnTodoIsNeverLeftUnstoppedAtItsOldGeneration: on the native route the issue
// worker clears a stop (applyTaskLifecycle, ResumeStopped) in the transaction that hands the
// person's todo to the workflow, whose re-entry starts the child's next generation. A listing that
// takes the todo's revision first, while the stop holds, leaves that event outdated (dispatchIssue),
// so the child would stay done at its old generation once the stop clears, and no pass re-enters
// it. The listing must hold at the revision before the todo. This is one order that gives the
// R36 cross-project-stop result (ACME-2); that run's logs do not prove it was the order there.
func TestAStoppedChildsOwnTodoIsNeverLeftUnstoppedAtItsOldGeneration(t *testing.T) {
	t.Parallel()
	person, controller := dispatch.Actor{Kind: "user", ID: "a-person"}, dispatch.Actor{Kind: "session", ID: "ses-controller"}
	for _, tc := range []struct {
		name      string
		mover     dispatch.Actor
		fields    map[string]any
		readFirst bool
	}{
		{name: "the listing reads the todo's sequence first", mover: person, fields: map[string]any{}, readFirst: true},
		{name: "the listing reads a controller's todo first", mover: controller,
			fields: map[string]any{"status_role": string(claim.RoleController)}, readFirst: true},
		{name: "control: the event first", mover: person, fields: map[string]any{}},
	} {
		readFirst := tc.readFirst
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newListedTodoRig(t, tc.mover, tc.fields)
			if readFirst {
				r.listed()
				r.todoEvent()
			} else {
				r.todoEvent()
				r.listed()
			}
			got := readIssue(t, r.w.pool, writeChild)
			readmitted := got.StoppedBy == "" && got.Generation == 2 && got.ReadmittedSeq == 2
			held := got.StoppedBy == writeRoot && got.Generation == 1
			if !readmitted && !held {
				t.Errorf("%s after its own todo stands at %s/%s, sequence %d, generation %d, re-admitted at %d, stopped by %q: "+
					"want it re-admitted at generation 2 on sequence 2 with no stop, or still stopped by %s at generation 1",
					writeChild, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.ReadmittedSeq, got.StoppedBy, writeRoot)
			}
			if !readmitted {
				t.Errorf("%s was not re-admitted on its own todo (%s first): generation %d, stopped by %q; the rig must re-admit it",
					writeChild, map[bool]string{true: "listing", false: "event"}[readFirst], got.Generation, got.StoppedBy)
			}
		})
	}
}

// TestAStoppedRootsOwnTodoIsNeverLeftUnstoppedAtItsOldGeneration is the root's case of the test
// above, on the daemon's task path (newBacklogStopRig): a person's backlog stops the running root, the
// person sets it back to todo and then retitles it. A listing that reads the root at todo past the
// retitle, while the stop holds, then the owed admission pass that applies what the listing retained,
// must leave the todo to its own event (listingHoldsStoppedTodo): had they taken the retitle's
// revision, the todo's event would be outdated, and the root would stand done at its old generation
// with no stop once the issue worker's custody write cleared it. The control takes the notifications
// with no listing before them.
func TestAStoppedRootsOwnTodoIsNeverLeftUnstoppedAtItsOldGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reads int
	}{
		{name: "control: the notifications with no listing before them"},
		{name: "the listing reads the root at todo past the retitle first", reads: 1},
		{name: "two listings read the root at todo past the retitle first", reads: 2},
	} {
		reads := tc.reads
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself", backlogStopRoot, stopped)
			}
			todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			retitle := rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" })
			for pass := range reads {
				rig.pass(t)
				if _, err := rig.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("root-todo-%d", pass), intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatalf("the admission pass after listing %d of %s: %v", pass+1, backlogStopRoot, err)
				}
				rig.settle(t)
			}
			rig.receive(t, todo)
			rig.receive(t, retitle)
			got := readIssue(t, rig.w.pool, backlogStopRoot)
			if got.StoppedBy != "" || got.Generation != stopped.Generation+1 {
				t.Fatalf("%s after its person's todo and a retitle, with %d listings before their notifications, stands at %s/%s, sequence %d, "+
					"generation %d, stopped by %q; want it resumed once by its own todo, at generation %d with no stop",
					backlogStopRoot, reads, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.StoppedBy, stopped.Generation+1)
			}
		})
	}
}

// failingRootDispatch is the stand-in Dispatch of newBacklogStopRig, except that it fails the next
// history reads of the root's event log (EventsAfter) and the next reads back of its stored todo by id
// (IssueEvent), as an unreachable Dispatch does.
type failingRootDispatch struct {
	*backlogStopDispatch
	todo int64

	failMu        sync.Mutex
	history, read int
	failed        int
}

func (d *failingRootDispatch) fails(left *int) bool {
	d.failMu.Lock()
	defer d.failMu.Unlock()
	if *left == 0 {
		return false
	}
	*left--
	d.failed++
	return true
}

func (d *failingRootDispatch) failures() int {
	d.failMu.Lock()
	defer d.failMu.Unlock()
	return d.failed
}

func (d *failingRootDispatch) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if key == backlogStopRoot && d.fails(&d.history) {
		return nil, &dispatch.TransientError{Err: errors.New("the stand-in Dispatch does not answer the event log of " + key)}
	}
	return d.backlogStopDispatch.EventsAfter(ctx, key, after)
}

func (d *failingRootDispatch) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if key == backlogStopRoot && id == d.todo && d.fails(&d.read) {
		return nil, false, &dispatch.TransientError{Err: fmt.Errorf("the stand-in Dispatch does not answer event %d of %s", id, key)}
	}
	return d.backlogStopDispatch.IssueEvent(ctx, key, id)
}

// TestAStoppedRootsListedTodoIsHandedOverAgainWhenTheListingsReadFails: the listing holds the
// stopped root at its record and hands its person's todo to the issue worker as that event
// (listingHoldsStoppedTodo, offerListedEvents), and the stream never delivers the todo or the retitle
// after it. A snapshot reload does not hand over that todo while the stop is recorded. So when the
// listing cannot read the root's event log, the issue reconcile must decide the root again, and when
// the issue worker cannot read the stored todo back, the same event must be offered again: each
// once the paced retry is due (runIssueReconciliation), with no other listing. The root resumes
// once, and the late notifications change nothing. The control has no failed read.
func TestAStoppedRootsListedTodoIsHandedOverAgainWhenTheListingsReadFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		history, read int
	}{
		{name: "control: every read answers"},
		{name: "the listing cannot read the root's event log", history: 1},
		{name: "the issue worker cannot read the stored todo back", read: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself", backlogStopRoot, stopped)
			}
			todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			retitle := rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" })
			failing := &failingRootDispatch{backlogStopDispatch: rig.client, todo: 1000 + todo.Seq, history: tc.history, read: tc.read}
			rig.w.dispatch = failing
			rig.pass(t)
			queue := rig.w.taskIssues
			for due := 0; queue.owesRetry() || rig.w.owesIssueReconcile(); due++ {
				if due == 5 {
					t.Fatalf("%s still owes a retry after %d paced retries", backlogStopRoot, due)
				}
				// What runIssueReconciliation runs each time its paced retry is due.
				queue.retry(t.Context())
				rig.w.reconcileOwed(t.Context())
				rig.settle(t)
			}
			if got, want := failing.failures(), tc.history+tc.read; got != want {
				t.Fatalf("premise: the stand-in Dispatch failed %d reads, want %d", got, want)
			}
			got := readIssue(t, rig.w.pool, backlogStopRoot)
			if got.StoppedBy != "" || got.Generation != stopped.Generation+1 {
				t.Fatalf("%s after a listing past its person's todo and a retitle, whose notifications never arrive, stands at %s/%s, sequence %d, "+
					"generation %d, stopped by %q; want it resumed once by its own todo, at generation %d with no stop",
					backlogStopRoot, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.StoppedBy, stopped.Generation+1)
			}
			rig.receive(t, todo)
			rig.receive(t, retitle)
			if late := readIssue(t, rig.w.pool, backlogStopRoot); late.StoppedBy != "" || late.Generation != stopped.Generation+1 {
				t.Fatalf("%s after the late notifications stands at generation %d, stopped by %q; want generation %d with no stop",
					backlogStopRoot, late.Generation, late.StoppedBy, stopped.Generation+1)
			}
		})
	}
}

// TestAStoppedRootsOwnTodoThatTheWorkflowsListingReadsFirstIsTheIssueWorkers: the listing the
// workflow reconciles outside the task admission (reconcileListing, which repository recovery and the
// retry of a listing's left-out writes run) reads a stopped root past its person's todo, whose
// notification has not arrived. Only the newest own status move decides a stopped root. Where it is
// that todo, only the issue worker's custody write clears the stop on the native route, so the listing
// must hand that todo to the issue worker as its own event (listingHoldsStoppedTodo) and apply none of
// it itself: an apply through the workflow's own handlers keeps the stop and marks the event taken,
// and the issue worker then skips its notification as a duplicate. The root resumes once, and the late
// notifications change nothing. Where the person moved the root on after that todo, a close or an
// in_progress, that later move decides: the listing records it, the todo's late notification clears
// no stop, and the root never resumes. The control takes the notifications with no listing before
// them.
func TestAStoppedRootsOwnTodoThatTheWorkflowsListingReadsFirstIsTheIssueWorkers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		listed bool
		// later is the status of the person's move after the todo; empty for a retitle.
		later string
	}{
		{name: "control: the notifications with no listing before them"},
		{name: "the workflow's listing reads the root at todo past the retitle first", listed: true},
		{name: "only the newest own status move decides: a close after the todo", listed: true, later: record.DoneStatus},
		{name: "only the newest own status move decides: an in_progress after the todo", listed: true, later: "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself", backlogStopRoot, stopped)
			}
			todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			var later intake.DispatchIssue
			if tc.later != "" {
				later = rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(tc.later))
			} else {
				later = rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" })
			}
			want := func(got *record.Issue) bool {
				switch tc.later {
				case "":
					return got.StoppedBy == "" && got.Generation == stopped.Generation+1
				case record.DoneStatus:
					return got.Generation == stopped.Generation && got.DispatchStatus == tc.later && got.LastDispatchSeq == later.Seq
				}
				return got.StoppedBy == backlogStopRoot && got.Generation == stopped.Generation && got.DispatchStatus == tc.later && got.LastDispatchSeq == later.Seq
			}
			wanted := fmt.Sprintf("want it resumed once by its own todo, which the issue worker applies, at generation %d with no stop", stopped.Generation+1)
			if tc.later != "" {
				wanted = fmt.Sprintf("want the person's later %s at %d recorded, no resume at generation %d, and the stop kept unless the issue closed",
					tc.later, later.Seq, stopped.Generation)
			}
			if tc.listed {
				rig.client.mu.Lock()
				listing := slices.Clone(rig.client.listed)
				rig.client.mu.Unlock()
				if _, _, err := rig.w.reconcileListing(t.Context(), listing, nil, false, nil); err != nil {
					t.Fatalf("the workflow's listing of %s: %v", backlogStopRoot, err)
				}
				rig.settle(t)
				if got := readIssue(t, rig.w.pool, backlogStopRoot); !want(got) {
					t.Fatalf("%s after the workflow's listing past its person's todo at %d and a later event at %d stands at %s/%s, Dispatch %s, sequence %d, "+
						"generation %d, stopped by %q; %s", backlogStopRoot, todo.Seq, later.Seq, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq,
						got.Generation, got.StoppedBy, wanted)
				}
			}
			rig.receive(t, todo)
			rig.receive(t, later)
			if got := readIssue(t, rig.w.pool, backlogStopRoot); !want(got) {
				t.Fatalf("%s after the notifications of its person's todo and the later event stands at %s/%s, Dispatch %s, sequence %d, generation %d, "+
					"stopped by %q; %s", backlogStopRoot, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, got.Generation, got.StoppedBy, wanted)
			}
		})
	}
}

// TestAStoppedRootsTodoRecordedAtItsOwnSequenceBeforeItAppliedIsHandedOverByALevelListing: the
// stopped root's record shows todo, and the stream never delivers its person's todo: a listing that
// proved that move recorded the root at the move's own sequence, or a later edit of the root, whose
// notification arrived, recorded it at that edit's sequence. A later listing level with that record,
// the task admission's or the workflow's own, must still hand that todo to the issue worker
// (listingHoldsStoppedTodo reads from the event that holds the root, unappliedTodoFrom): the root
// resumes once, and nothing else would ever clear its stop. Only the newest own status move decides a
// stopped root, so where the person moved it to backlog and back to todo again, the listing hands over
// only that newest todo, and the root resumes at it. The control delivers the newest todo's
// notification.
func TestAStoppedRootsTodoRecordedAtItsOwnSequenceBeforeItAppliedIsHandedOverByALevelListing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		listing func(*testing.T, *backlogStopRig, intake.DispatchIssue)
	}{
		{name: "control: the todo's notification arrives", listing: func(t *testing.T, rig *backlogStopRig, todo intake.DispatchIssue) {
			rig.receive(t, todo)
		}},
		{name: "the task admission's listing", listing: func(t *testing.T, rig *backlogStopRig, _ intake.DispatchIssue) { rig.pass(t) }},
		{name: "the workflow's listing", listing: func(t *testing.T, rig *backlogStopRig, _ intake.DispatchIssue) {
			rig.client.mu.Lock()
			listing := slices.Clone(rig.client.listed)
			rig.client.mu.Unlock()
			if _, _, err := rig.w.reconcileListing(t.Context(), listing, nil, false, nil); err != nil {
				t.Fatalf("the workflow's listing of %s: %v", backlogStopRoot, err)
			}
			rig.settle(t)
		}},
	} {
		for _, variant := range []struct {
			name              string
			retitled, stopped bool
		}{
			{name: "recorded at the todo's own sequence"},
			{name: "recorded at a later retitle's sequence", retitled: true},
			{name: "only the newest own status move decides: recorded past a backlog and a second todo", retitled: true, stopped: true},
		} {
			t.Run(tc.name+", "+variant.name, func(t *testing.T) {
				t.Parallel()
				rig := newBacklogStopRig(t, false)
				rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
				stopped := readIssue(t, rig.w.pool, backlogStopRoot)
				if stopped == nil || stopped.StoppedBy != backlogStopRoot || stopped.StopSeq == 0 {
					t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself at that event's sequence", backlogStopRoot, stopped)
				}
				todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
				if variant.stopped {
					rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
					todo = rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
				}
				recordedAt := todo.Seq
				if variant.retitled {
					recordedAt = rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" }).Seq
				}
				if _, err := rig.w.pool.Exec(t.Context(), `update issues set dispatch_status = 'todo', last_dispatch_seq = $2 where key = $1`,
					backlogStopRoot, recordedAt); err != nil {
					t.Fatalf("record %s at todo at %d: %v", backlogStopRoot, recordedAt, err)
				}
				tc.listing(t, rig, todo)
				got := readIssue(t, rig.w.pool, backlogStopRoot)
				if got.StoppedBy != "" || got.Generation != stopped.Generation+1 || got.ReadmittedSeq != todo.Seq {
					t.Fatalf("%s, recorded at todo at %d before its person's newest todo %d applied, stands at %s/%s, sequence %d, generation %d, "+
						"re-admitted at %d, stopped by %q; want it resumed once by that todo at generation %d with no stop",
						backlogStopRoot, recordedAt, todo.Seq, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.ReadmittedSeq, got.StoppedBy,
						stopped.Generation+1)
				}
			})
		}
	}
}

// TestOnlyTheNewestOwnStatusMoveDecidesAStoppedRootThatAListingShowsUnderANewParent: the person moved
// the stopped root back to todo and then gave it a parent, and neither notification arrives, so a
// listing is the first to see the parent. A reparent is no status move, so the todo is still the
// root's newest own status move: each listing, the task admission's and the workflow's own, must hand
// it to the issue worker, and the root resumes once at that todo. The control delivers the todo's
// notification.
func TestOnlyTheNewestOwnStatusMoveDecidesAStoppedRootThatAListingShowsUnderANewParent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		listing func(*testing.T, *backlogStopRig, intake.DispatchIssue)
	}{
		{name: "control: the todo's notification arrives", listing: func(t *testing.T, rig *backlogStopRig, todo intake.DispatchIssue) {
			rig.receive(t, todo)
		}},
		{name: "the task admission's listing", listing: func(t *testing.T, rig *backlogStopRig, _ intake.DispatchIssue) { rig.pass(t) }},
		{name: "the workflow's listing", listing: func(t *testing.T, rig *backlogStopRig, _ intake.DispatchIssue) {
			rig.client.mu.Lock()
			listing := slices.Clone(rig.client.listed)
			rig.client.mu.Unlock()
			if _, _, err := rig.w.reconcileListing(t.Context(), listing, nil, false, nil); err != nil {
				t.Fatalf("the workflow's listing of %s: %v", backlogStopRoot, err)
			}
			rig.settle(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself", backlogStopRoot, stopped)
			}
			todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			parent := backlogStopWaiting
			rig.client.move(t, backlogStopRoot, "parent", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Parent = &parent })
			tc.listing(t, rig, todo)
			got := readIssue(t, rig.w.pool, backlogStopRoot)
			if got.StoppedBy != "" || got.Generation != stopped.Generation+1 || got.ReadmittedSeq != todo.Seq {
				t.Fatalf("%s after its person's todo at %d and a new parent %s, whose notifications never arrive, stands at %s/%s, sequence %d, generation %d, "+
					"re-admitted at %d, stopped by %q; want it resumed once by that todo at generation %d with no stop",
					backlogStopRoot, todo.Seq, parent, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.ReadmittedSeq, got.StoppedBy,
					stopped.Generation+1)
			}
		})
	}
}

// lostTodoReadDispatch serves the child's event log, but Dispatch cannot read its stored todo back
// by id (IssueEvent finds nothing).
type lostTodoReadDispatch struct{ *eventLogDispatch }

func (lostTodoReadDispatch) IssueEvent(context.Context, string, int64) (json.RawMessage, bool, error) {
	return nil, false, nil
}

// TestAStoppedChildsOwnTodoWhoseStreamEventIsLostResumesFromTheListingOnce: the listing holds the
// stopped, parked child at its record (listingHoldsStoppedTodo), and only the issue worker's apply
// of the person's todo clears the stop. When the stream never delivers that event, the listing must
// hand the stored event at the proven move (sequence 2, id 1002) to the issue worker, which reads it
// back from Dispatch and applies it as a delivery: the child resumes at its own move, once, and
// last_dispatch_seq moves only forward. The snapshot recovery (recoverTaskChildTodo) does not cover
// this child: it takes only a reopen with retained check results. Where the stored event cannot be
// read back, the stop and the hold stay and the issue is read and listed again.
func TestAStoppedChildsOwnTodoWhoseStreamEventIsLostResumesFromTheListingOnce(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	for _, tc := range []struct {
		name     string
		event    string // "": the stream never delivers the todo; "before"/"after": it does, before or after the replay runs
		lostRead bool
	}{
		{name: "the stream never delivers the todo"},
		{name: "control: the stream delivers the todo before the replay runs", event: "before"},
		{name: "control: the stream delivers the todo after the replay ran", event: "after"},
		{name: "the stored todo cannot be read back", lostRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newListedTodoRig(t, person, map[string]any{})
			gate := make(chan struct{})
			r.queue.ready = gate
			if tc.lostRead {
				r.w.dispatch = lostTodoReadDispatch{r.w.dispatch.(*eventLogDispatch)}
			}
			drained := func() {
				t.Helper()
				testwait.Eventually(t, "the issue worker runs what the listing handed it", func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return len(r.queue.issues) == 0
				})
			}
			r.listed()
			if tc.event == "before" {
				r.todoEvent()
			}
			close(gate)
			if tc.lostRead {
				testwait.Eventually(t, "the listing owes another read of "+writeChild+" at its todo's sequence 2", func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return r.queue.retryReads[writeChild] == 2
				})
				if got := readIssue(t, r.w.pool, writeChild); got.StoppedBy != writeRoot || got.Generation != 1 || got.LastDispatchSeq != 1 {
					t.Fatalf("%s whose stored todo cannot be read back stands at sequence %d, generation %d, stopped by %q; want it still held, "+
						"stopped by %s at generation 1 and sequence 1", writeChild, got.LastDispatchSeq, got.Generation, got.StoppedBy, writeRoot)
				}
				return
			}
			drained()
			if tc.event == "after" {
				r.todoEvent()
			}
			for pass, what := range []string{"after the listing", "after a second listing"} {
				if pass == 1 {
					r.listed()
					drained()
				}
				got := readIssue(t, r.w.pool, writeChild)
				if got.StoppedBy != "" || got.Generation != 2 || got.ReadmittedSeq != 2 || got.LastDispatchSeq != 2 {
					t.Fatalf("%s %s stands at %s/%s, sequence %d, generation %d, re-admitted at %d, stopped by %q: "+
						"want it resumed once, at generation 2 on its own todo at sequence 2, with no stop",
						writeChild, what, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.ReadmittedSeq, got.StoppedBy)
				}
			}
			r.queue.mu.Lock()
			owed := r.queue.retryReads[writeChild]
			r.queue.mu.Unlock()
			if owed != 0 {
				t.Errorf("the resumed %s still owes a read at %d", writeChild, owed)
			}
		})
	}
}
