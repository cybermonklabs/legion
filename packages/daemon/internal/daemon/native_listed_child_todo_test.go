package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// listedTodoRig drives the native listing and the child's own todo event.
type listedTodoRig struct {
	t     *testing.T
	w     *workflowRuntime
	queue *taskIssueQueue
	todo  dispatch.WorkflowSnapshot
	seq   int64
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
	return placedListedTodoRig(t, w, snapshot)
}

func placedListedTodoRig(t *testing.T, w *workflowRuntime, snapshot dispatch.WorkflowSnapshot) listedTodoRig {
	t.Helper()
	queue, err := newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: snapshot},
		func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready, queue.lifecycleHandlers = life, make(chan struct{}), admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life
	return listedTodoRig{t: t, w: w, queue: queue, todo: snapshot, seq: snapshot.Revision}
}

// listed is the native listing (reconcileIssues, reconcileTaskAdmission) of the child at the todo's
// sequence, then the owed admission pass that applies the listing admission retained.
func (r listedTodoRig) listed() {
	r.t.Helper()
	under := writeRoot
	summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B",
		Parent: &under, LastSeq: r.seq}
	if err := r.w.reconcileTaskAdmission(r.t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
		r.t.Fatalf("the listing of %s at sequence %d: %v", writeChild, r.seq, err)
	}
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), "listed-todo-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatalf("the admission pass after the listing of %s: %v", writeChild, err)
	}
}

// todoEvent is the person's todo of the child, delivered to the issue worker as its own event.
func (r listedTodoRig) todoEvent() {
	r.t.Helper()
	if _, err := r.queue.applyLifecycle(r.t.Context(), r.todo, nativeLifecycleHint(writeChild, r.seq), r.queue.work.dispatch.IssueEvent); err != nil {
		r.t.Fatalf("the person's todo of %s: %v", writeChild, err)
	}
}

func newRunningChildTodoRig(t *testing.T, mover dispatch.Actor, statusRole string, cursor int64) listedTodoRig {
	t.Helper()
	under := map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}}
	moved := map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}}
	if statusRole != "" {
		moved["status_role"] = statusRole
	}
	log := []json.RawMessage{
		nativeStatusMove(writeChild, 4, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}, "in_progress", under),
		nativeStatusMove(writeChild, 5, mover, "todo", moved),
	}
	w, client, _ := writeBoard(t, "todo", 5, log, nil)
	w.dispatch = heldChildLog{client}
	parent := writeRoot
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "todo", Rank: "B",
		LastDispatchSeq: cursor, TodoMoveSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	snapshot := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Status: "todo", Revision: 5,
		Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}}
	return placedListedTodoRig(t, w, snapshot)
}

func TestARunningChildsListedTodoDecidesAsItsOwnEventDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		mover      dispatch.Actor
		statusRole string
	}{
		{name: "a person's todo", mover: dispatch.Actor{Kind: "user", ID: "a-person"}},
		{name: "a controller's todo", mover: dispatch.Actor{Kind: "session", ID: "ses-controller"}, statusRole: string(claim.RoleController)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			list := func(t *testing.T, cursor int64, replay int) *record.Issue {
				t.Helper()
				r := newRunningChildTodoRig(t, tc.mover, tc.statusRole, cursor)
				listAndWaitForReplay(t, r, replay)
				got := readIssue(t, r.w.pool, writeChild)
				if got.Generation != 2 || got.ReadmittedSeq != 5 || got.LastDispatchSeq != 5 {
					t.Errorf("the listing alone leaves generation %d, re-admission %d and cursor %d; want generation 2 on its todo at 5",
						got.Generation, got.ReadmittedSeq, got.LastDispatchSeq)
				}
				r.todoEvent()
				return readIssue(t, r.w.pool, writeChild)
			}
			var byEvent, byListing *record.Issue
			t.Run("event first", func(t *testing.T) {
				r := newRunningChildTodoRig(t, tc.mover, tc.statusRole, 3)
				r.todoEvent()
				r.listed()
				byEvent = readIssue(t, r.w.pool, writeChild)
			})
			t.Run("listing first with the daemon echo pending", func(t *testing.T) { byListing = list(t, 3, 2) })
			t.Run("listing first with only one status change pending", func(t *testing.T) { list(t, 4, 0) })
			if byEvent == nil || byListing == nil {
				t.Fatalf("%s has no record after one of the two orders: event first %v, listing first %v", writeChild, byEvent != nil, byListing != nil)
			}
			if byEvent.Generation != 2 || byEvent.ReadmittedSeq != 5 {
				t.Fatalf("control: %s after its own todo event at sequence 5 stands at generation %d, re-admitted at %d; want generation 2 on sequence 5",
					writeChild, byEvent.Generation, byEvent.ReadmittedSeq)
			}
			if byListing.Generation != byEvent.Generation || byListing.ReadmittedSeq != byEvent.ReadmittedSeq || byListing.LastDispatchSeq != byEvent.LastDispatchSeq {
				t.Fatalf("%s listed at its todo before the event stands at generation %d, re-admitted at %d, sequence %d, status %s (Dispatch status %s); "+
					"its own event first gives generation %d, re-admitted at %d, sequence %d: the listing must decide the todo as the event does",
					writeChild, byListing.Generation, byListing.ReadmittedSeq, byListing.LastDispatchSeq, byListing.Status, byListing.DispatchStatus,
					byEvent.Generation, byEvent.ReadmittedSeq, byEvent.LastDispatchSeq)
			}
		})
	}
}

func listAndWaitForReplay(t *testing.T, r listedTodoRig, want int) {
	t.Helper()
	ready := make(chan struct{})
	r.queue.ready = ready
	var applied atomic.Int32
	r.queue.apply = func(context.Context, dispatch.WorkflowSnapshot) error {
		applied.Add(1)
		return nil
	}
	r.listed()
	r.queue.mu.Lock()
	queued := r.queue.issues[writeChild] != nil
	r.queue.mu.Unlock()
	close(ready)
	if queued != (want > 0) {
		t.Errorf("the listing offered replay = %t, want %d stored events applied", queued, want)
		if queued {
			t.FailNow()
		}
		return
	}
	if want == 0 {
		return
	}
	testwait.Eventually(t, "the issue worker applies every event the listing offered", func() bool {
		if int(applied.Load()) < want {
			return false
		}
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
	if got := int(applied.Load()); got != want {
		t.Errorf("the listing replay applied %d events, want %d", got, want)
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
// after it. A root stopped before it ever had a handout gets no todo from a snapshot reload:
// recoverTaskRootReopen reads no history for it. So when the listing cannot read the root's event
// log, the issue reconcile must decide the root again, and when the issue worker cannot read the
// stored todo back, the same event must be offered again: each when the test runs the owed retry, as
// runIssueReconciliation does once it is due, with no other listing. A root that had a handout resumes
// the same way. The queue forgets the issue before the failed replay is kept, so the test waits until
// the retry is owed, or has run already. One row holds the issue worker's warning about the failed
// replay (pausingHandler) until the test has seen the queue forget the root with no replay kept, and
// fails if that warning never comes. The root resumes once, and the late notifications change nothing.
// The controls have no failed read.
func TestAStoppedRootsListedTodoIsHandedOverAgainWhenTheListingsReadFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		history, read int
		holdWarning   bool
		handout       bool
	}{
		{name: "control: every read answers"},
		{name: "the listing cannot read the root's event log", history: 1},
		{name: "the issue worker cannot read the stored todo back", read: 1},
		{name: "the issue worker cannot read the stored todo back and its warning is held", read: 1, holdWarning: true},
		{name: "control: a root that had a handout, every read answers", handout: true},
		{name: "a root that had a handout: the listing cannot read its event log", history: 1, handout: true},
		{name: "a root that had a handout: the issue worker cannot read the stored todo back", read: 1, handout: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			if tc.handout {
				seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					return records.StartHandout(ctx, tx, backlogStopRoot)
				})
				if handed := readIssue(t, rig.w.pool, backlogStopRoot); handed == nil || handed.HandoutSeq == 0 {
					t.Fatalf("premise: %s after its handout = %+v, want a handout recorded", backlogStopRoot, handed)
				}
			}
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself", backlogStopRoot, stopped)
			}
			todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			retitle := rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" })
			failing := &failingRootDispatch{backlogStopDispatch: rig.client, todo: 1000 + todo.Seq, history: tc.history, read: tc.read}
			rig.w.dispatch = failing
			release := func() {}
			var reached chan struct{}
			if tc.holdWarning {
				reached = make(chan struct{})
				held, once := make(chan struct{}), &sync.Once{}
				release = func() { once.Do(func() { close(held) }) }
				t.Cleanup(release)
				rig.w.log = slog.New(&pausingHandler{Handler: rig.w.log.Handler(), msg: "could not replay an event a listing left to the issue worker",
					reached: reached, release: held, once: &sync.Once{}})
			}
			rig.pass(t)
			queue := rig.w.taskIssues
			if tc.holdWarning {
				select {
				case <-reached:
				case <-time.After(time.Minute):
					t.Fatalf("the issue worker logged no failed replay of %s within a minute, so the row holds nothing", backlogStopRoot)
				}
				testwait.Eventually(t, "the queue to have forgotten "+backlogStopRoot+" with its failed replay not yet kept", func() bool {
					queue.mu.Lock()
					defer queue.mu.Unlock()
					_, working := queue.issues[backlogStopRoot]
					return !working && len(queue.retryReplays) == 0
				})
				release()
			}
			if tc.history+tc.read > 0 {
				testwait.Eventually(t, "the failed read of "+backlogStopRoot+" to be owed to the paced retry, or retried already", func() bool {
					if queue.owesRetry() || rig.w.owesIssueReconcile() {
						return true
					}
					now := readIssue(t, rig.w.pool, backlogStopRoot)
					return failing.failures() == tc.history+tc.read && now.StoppedBy == "" && now.Generation == stopped.Generation+1
				})
			}
			for due := 0; queue.owesRetry() || rig.w.owesIssueReconcile(); due++ {
				if due == 5 {
					t.Fatalf("%s still owes a retry after %d paced retries", backlogStopRoot, due)
				}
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

// TestAStoppedRootWithAParentInItsRecordLeavesItsOwnTodoToItsOwnEvent: xpRoot is the root of its own
// tree and its record names a parent (ACME-2, newXPRig), so a listing takes it through the child
// block of reconcileTaskAdmission, not the root block, which wants no parent on either side. A listing
// that reads it at todo past a later edit, while the stop holds, must leave the person's todo to its
// own event (listingHoldsStoppedTodo) and hand that event to the issue worker: the root resumes once,
// at its next generation, re-admitted by that todo, before the notifications arrive, and the late
// notifications change nothing. The control takes the notifications with no listing before them.
func TestAStoppedRootWithAParentInItsRecordLeavesItsOwnTodoToItsOwnEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		listed bool
	}{
		{name: "control: the notifications with no listing before them"},
		{name: "the listing reads the root at todo past a later edit first", listed: true},
	} {
		listed := tc.listed
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newXPRig(t, xpShape{})
			r.stop(r.notice(), false)
			todo := r.todo()
			edit := r.update("retitled in Dispatch", "title")
			edit.Lifecycle = false
			resumedOnce := func(when string) {
				t.Helper()
				got := r.issue()
				readmission := got.Readmitted()
				if got.StoppedBy != "" || got.Generation != r.stopped.Generation+1 || readmission == nil || readmission.Seq != todo.Revision {
					t.Fatalf("%s, a root with the parent %s in its record, %s, with its person's todo at %d and an edit at %d, stands at %s/%s, "+
						"cursor %d, generation %d (stopped at %d), stopped by %q, re-admitted by %+v; want it resumed once by its own todo, at generation %d",
						xpRoot, xpParent, when, todo.Revision, edit.Revision, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, r.stopped.Generation,
						got.StoppedBy, readmission, r.stopped.Generation+1)
				}
			}
			if listed {
				summaries, err := r.board.ListIssues(t.Context(), "LEGION", nil)
				if err != nil {
					t.Fatalf("the listing of %s: %v", xpRoot, err)
				}
				if err := r.w.reconcileTaskAdmission(t.Context(), summaries, false); err != nil {
					t.Fatalf("the listing of %s at %d: %v", xpRoot, edit.Revision, err)
				}
				r.settle()
				r.pass()
				resumedOnce("after a listing past both and before their notifications")
			}
			r.read(todo)
			r.read(edit)
			resumedOnce("after the notifications")
		})
	}
}

func (r *xpRig) update(title string, changed ...string) intake.IssueHint {
	return r.board.store(xpRoot, "issue.updated", gcPerson, map[string]any{"key": xpRoot, "title": title, "status": "todo", "rank": "Y",
		"labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": changed, "parent": xpParent})
}

func (r *xpRig) settle() {
	r.t.Helper()
	(&gcRig{t: r.t, queue: r.queue}).settle()
}

// lostTodoReadDispatch serves the child's event log, but Dispatch cannot read its stored todo back
// by id (IssueEvent finds nothing).
type lostTodoReadDispatch struct {
	*eventLogDispatch
	reads atomic.Int32
}

func (d *lostTodoReadDispatch) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if key != writeChild || id != 1002 {
		return d.eventLogDispatch.IssueEvent(ctx, key, id)
	}
	d.reads.Add(1)
	return nil, false, nil
}

// TestAStoppedChildsOwnTodoWhoseStreamEventIsLostResumesFromTheListingOnce: the listing holds the
// stopped, parked child at its record (listingHoldsStoppedTodo), and only the issue worker's apply
// of the person's todo clears the stop. When the stream never delivers that event, the listing must
// hand the stored event at the proven move (sequence 2, id 1002) to the issue worker, which reads it
// back from Dispatch and applies it as a delivery: the child resumes at its own move, once, and
// last_dispatch_seq moves only forward. The snapshot recovery (recoverTaskChildTodo) does not cover
// this child: it takes only a reopen with retained check results. Where the stored event cannot be
// read back, the stop and the hold stay while the worker retries that event.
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
			var missing *lostTodoReadDispatch
			if tc.lostRead {
				missing = &lostTodoReadDispatch{eventLogDispatch: r.w.dispatch.(*eventLogDispatch)}
				r.w.dispatch = missing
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
				for want := int32(1); want <= 2; want++ {
					testwait.Eventually(t, "the stopped child's exact Todo replay to remain owed", func() bool {
						events, _ := owedListedReplay(r.queue, writeChild)
						return missing.reads.Load() == want && slices.Equal(events, []int64{1002})
					})
					if want == 1 {
						r.queue.retry(t.Context())
					}
				}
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

type probeMove struct {
	seq    int64
	by     dispatch.Actor
	status string
	role   string
	title  bool
	labels []string
	label  string
}

func newProbeRig(t *testing.T, shown string, moves []probeMove, seed func(*record.Issue)) heldChildRig {
	t.Helper()
	var log []json.RawMessage
	last := int64(0)
	for _, m := range moves {
		fields := map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}}
		if m.role != "" {
			fields["status_role"] = m.role
		}
		if m.title {
			fields["title"], fields["changed"] = "a new title", []string{"title"}
		}
		if m.labels != nil {
			fields["labels"] = m.labels
		}
		if m.label != "" {
			fields["legion_label_change"], fields["changed"] = m.label, []string{"labels"}
		}
		log = append(log, nativeStatusMove(writeChild, m.seq, m.by, m.status, fields))
		last = m.seq
	}
	w, client, _ := writeBoard(t, "todo", last, log, nil)
	w.dispatch = heldChildLog{client}
	parent := writeRoot
	child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: shown, Rank: "B",
		LastDispatchSeq: 4, TodoMoveSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if seed != nil {
		seed(&child)
	}
	putOutboxIssue(t, w.pool, w.records, child)
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, failure,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-capture-probe-architect', 'capture', $1, $1, 'architect', 1, 'ses-agent', '', 'idle', '', 0, 0, 0, 0)`, writeRoot)
		return err
	})
	snaps := &heldChildSnapshots{snapshot: dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Status: "todo",
		Revision: last, Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}}}
	queue, err := newTaskIssueQueue(w, snaps, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready := make(chan struct{})
	close(ready)
	queue.life, queue.ready, queue.lifecycleHandlers = life, ready, admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life
	return heldChildRig{t: t, w: w, queue: queue, snaps: snaps}
}

type listedChildOutcome struct {
	generation uint64
	readmitted int64
	stoppedBy  string
	stoppedAt  int64
	phase      phase.Phase
	waiting    bool
	checks     string
}

// TestProbeListedTodoAgainstItsHistory: each history ends at todo. The listing that reads its end first
// must leave the child as its own events leave it.
func TestProbeListedTodoAgainstItsHistory(t *testing.T) {
	t.Parallel()
	person, agent := dispatch.Actor{Kind: "user", ID: "a-person"}, dispatch.Actor{Kind: "session", ID: "ses-agent"}
	controller := dispatch.Actor{Kind: "session", ID: "ses-controller"}
	role := string(claim.RoleController)
	entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	openCheck := record.StoredWait{Entered: entered, EnteredGeneration: 1,
		Checks: []record.WaitCheck{{ID: "c-child", When: "merge", Answer: "no result", Since: entered}}}
	wait, err := json.Marshal(openCheck)
	if err != nil {
		t.Fatal(err)
	}
	labelled := func(child *record.Issue) { child.HandedOver = true }
	verifying := func(child *record.Issue) {
		child.Phase, child.CloseWaitSince, child.CloseWait = phase.Verifying, &entered, wait
	}
	reentered := func(at, stoppedAt int64) listedChildOutcome {
		return listedChildOutcome{generation: 2, readmitted: at, stoppedAt: stoppedAt, phase: phase.Planning}
	}
	stopped := listedChildOutcome{generation: 1, stoppedBy: writeChild, stoppedAt: 5, phase: phase.Done}
	keptCheck := listedChildOutcome{generation: 1, phase: phase.Verifying, waiting: true, checks: string(wait)}
	for _, tc := range []struct {
		name  string
		moves []probeMove
		seed  func(*record.Issue)
		want  listedChildOutcome
	}{
		{"a agent todo", []probeMove{{seq: 5, by: agent, status: "todo"}}, nil, listedChildOutcome{generation: 1, phase: phase.Admitted}},
		{"b person todo, agent in_progress, agent todo", []probeMove{{seq: 5, by: person, status: "todo"}, {seq: 6, by: agent, status: "in_progress"}, {seq: 7, by: agent, status: "todo"}}, nil, reentered(5, 0)},
		{"c person backlog, agent todo", []probeMove{{seq: 5, by: person, status: "backlog"}, {seq: 6, by: agent, status: "todo"}}, nil, stopped},
		{"d agent backlog, same agent todo", []probeMove{{seq: 5, by: agent, status: "backlog"}, {seq: 6, by: agent, status: "todo"}}, nil, reentered(6, 5)},
		{"e parent park by the agent, agent todo", []probeMove{{seq: 5, by: agent, status: "backlog", role: "managing_parent"}, {seq: 6, by: agent, status: "todo"}}, nil, reentered(6, 0)},
		{"f person backlog, person todo, agent retitle", []probeMove{{seq: 5, by: person, status: "backlog"}, {seq: 6, by: person, status: "todo"}, {seq: 7, by: agent, status: "todo", title: true}}, nil, reentered(6, 0)},
		{"g agent todo, person in_progress, person todo", []probeMove{{seq: 5, by: agent, status: "todo"}, {seq: 6, by: person, status: "in_progress"}, {seq: 7, by: person, status: "todo"}}, nil, reentered(7, 0)},
		{"h controller backlog, agent todo", []probeMove{{seq: 5, by: controller, status: "backlog", role: role}, {seq: 6, by: agent, status: "todo"}}, nil, stopped},
		{"i person todo", []probeMove{{seq: 5, by: person, status: "todo"}}, nil, reentered(5, 0)},
		{"j person removes the label, person todo", []probeMove{{seq: 5, by: person, status: "in_progress", label: "removed"}, {seq: 6, by: person, status: "todo"}}, labelled, reentered(6, 0)},
		{"k verifying: controller backlog, person todo", []probeMove{{seq: 5, by: controller, status: "backlog", role: role}, {seq: 6, by: person, status: "todo"}}, verifying, keptCheck},
		{"l verifying: person todo", []probeMove{{seq: 5, by: person, status: "todo"}}, verifying, reentered(5, 0)},
		{"m verifying: controller backlog, controller todo", []probeMove{{seq: 5, by: controller, status: "backlog", role: role}, {seq: 6, by: controller, status: "todo", role: role}}, verifying, keptCheck},
		{"n agent backlog as managing parent, agent todo", []probeMove{{seq: 5, by: agent, status: "backlog", role: "managing_parent"}, {seq: 6, by: agent, status: "todo"}}, nil, reentered(6, 0)},
	} {
		for _, shown := range []string{"in_progress", "todo"} {
			t.Run(tc.name+", record shows "+shown, func(t *testing.T) {
				t.Parallel()
				last := tc.moves[len(tc.moves)-1].seq
				var replay int
				if len(tc.moves) > 1 {
					for _, move := range tc.moves {
						if !move.title {
							replay++
						}
					}
				}
				var beforeDelivery listedChildOutcome
				run := func(order string) (out listedChildOutcome) {
					t.Run(order, func(t *testing.T) {
						r := newProbeRig(t, shown, tc.moves, tc.seed)
						settle := func() {
							testwait.Eventually(t, "the issue worker is idle", func() bool {
								r.queue.mu.Lock()
								defer r.queue.mu.Unlock()
								return len(r.queue.issues) == 0
							})
						}
						view := func() listedChildOutcome {
							got := readIssue(t, r.w.pool, writeChild)
							out := listedChildOutcome{generation: got.Generation, readmitted: got.ReadmittedSeq,
								stoppedBy: got.StoppedBy, stoppedAt: got.StopSeq, phase: got.Phase, waiting: got.CloseWaitSince != nil}
							if len(got.CloseWait) != 0 && string(got.CloseWait) != "null" {
								var current record.StoredWait
								if err := json.Unmarshal(got.CloseWait, &current); err != nil {
									t.Fatalf("decode %s's verification wait: %v", writeChild, err)
								}
								encoded, err := json.Marshal(current)
								if err != nil {
									t.Fatalf("encode %s's verification wait: %v", writeChild, err)
								}
								out.checks = string(encoded)
							}
							return out
						}
						if order == "listing" {
							listAndWaitForReplay(t, listedTodoRig{t: t, w: r.w, queue: r.queue, seq: last}, replay)
							beforeDelivery = view()
						}
						for _, m := range tc.moves {
							if order == "prompt" {
								r.snaps.at(m.status, m.seq)
							} else {
								r.snaps.at("todo", last)
							}
							hint := intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1000 + m.seq, Revision: m.seq,
								Lifecycle: m.label == "removed" || !m.title && (dispatch.Parked(m.status) || m.status == "todo")}
							if err := r.queue.reconcile(t.Context(), hint); err != nil {
								t.Fatalf("event %d: %v", m.seq, err)
							}
							settle()
						}
						r.listing(last)
						out = view()
					})
					return out
				}
				prompt, late, listing := run("prompt"), run("late"), run("listing")
				if prompt != tc.want || late != tc.want {
					t.Errorf("the event orders left prompt %+v and late %+v, want %+v", prompt, late, tc.want)
				}
				if beforeDelivery != late {
					t.Errorf("the listing without deliveries left %+v; want %+v from late events", beforeDelivery, late)
				}
				t.Logf("RESULT %s | shown %s | prompt: %+v | late: %+v | listing first: %+v", tc.name, shown, prompt, late, listing)
				if listing != prompt && listing != late {
					t.Errorf("DIFFERS from both event orders")
				}
			})
		}
	}
}

func TestListedTodoReplayKeepsAnEarlierRestart(t *testing.T) {
	t.Parallel()
	for _, listingFirst := range []bool{false, true} {
		name := "notifications first"
		if listingFirst {
			name = "listing first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			child := record.Issue{Key: writeChild, Parent: &parent, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
				Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "todo", Rank: "B",
				LastDispatchSeq: 4, TodoMoveSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
			r := newListedProofRig(t, []json.RawMessage{
				listedProofMove(5, daemon, "in_progress", false),
				listedProofMove(6, listedProofPerson, "todo", false),
				listedProofNotice(7, 9),
			}, child, liveProofRoot())
			if listingFirst {
				r.snaps.at(7, false)
				listAndWaitForReplay(t, listedTodoRig{t: t, w: r.w, queue: r.queue, seq: 7}, 3)
			} else {
				r.snaps.at(5, false)
				r.snaps.snapshot.Status = "in_progress"
				echo := intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1005, Revision: 5}
				if err := r.queue.reconcile(t.Context(), echo); err != nil {
					t.Fatalf("apply the daemon's in_progress at 5: %v", err)
				}
				r.snaps.at(6, false)
				r.snaps.snapshot.Status = "todo"
				if err := r.queue.reconcile(t.Context(), nativeLifecycleHint(writeChild, 6)); err != nil {
					t.Fatalf("apply the person's todo at 6: %v", err)
				}
				r.notice(7)
			}
			if got := r.child(); got.Generation != 2 || got.ReadmittedSeq != 6 || got.StoppedBy != listedProofSource || got.StopSeq != 7 {
				t.Fatalf("the child after todo 6 and stop 7 has generation %d, readmitted at %d, stopped by %q at %d; want generation 2 from 6 held by %s at 7",
					got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, listedProofSource)
			}
		})
	}
}

func TestListedTodoReplayRetriesBeforeALaterNotification(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	agent := dispatch.Actor{Kind: "session", ID: "ses-agent"}
	r := newProbeRig(t, "in_progress", []probeMove{
		{seq: 5, by: person, status: "todo"},
		{seq: 6, by: agent, status: "in_progress"},
		{seq: 7, by: agent, status: "todo"},
	}, nil)
	gate := &listedProofGate{Client: r.w.dispatch, event: 1005, reached: make(chan struct{}), release: make(chan struct{}), failed: make(chan struct{})}
	r.w.dispatch = gate
	listedTodoRig{t: t, w: r.w, queue: r.queue, seq: 7}.listed()
	testwait.Receive(t, "the listing starts reading the person's todo at 5", gate.reached)
	close(gate.release)
	testwait.Eventually(t, "the failed todo read defers its replay", func() bool {
		events, _ := owedListedReplay(r.queue, writeChild)
		return len(events) > 0 && events[0] == 1005
	})

	later := nativeLifecycleHint(writeChild, 7)
	delivered := make(chan error, 1)
	if r.queue.offer(t.Context(), later, func(err error) { delivered <- err }) {
		if err := testwait.Receive(t, "the worker decides whether to apply the later todo", delivered); err == nil {
			if got := readIssue(t, r.w.pool, writeChild); got.Generation != 2 || got.ReadmittedSeq != 5 {
				t.Errorf("the worker applied todo 7 before retrying todo 5: generation %d, readmitted at %d, cursor %d",
					got.Generation, got.ReadmittedSeq, got.LastDispatchSeq)
			}
		}
	}

	r.queue.retry(t.Context())
	testwait.Eventually(t, "the ordered replay is no longer pending", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0 && len(r.queue.retryReplays) == 0
	})
	if got := readIssue(t, r.w.pool, writeChild); got.Generation != 2 || got.ReadmittedSeq != 5 {
		t.Fatalf("after retrying todo 5, the child has generation %d, readmitted at %d, cursor %d; want generation 2 from 5",
			got.Generation, got.ReadmittedSeq, got.LastDispatchSeq)
	}
	if !r.queue.offer(t.Context(), later, func(err error) { delivered <- err }) {
		t.Fatal("the worker refused the later notification when the replay was done")
	}
	if err := testwait.Receive(t, "the worker applies the later notification after retry", delivered); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, r.w.pool, writeChild); got.Generation != 2 || got.ReadmittedSeq != 5 {
		t.Fatalf("after redelivery of todo 7, the child has generation %d, readmitted at %d; want the one restart from 5",
			got.Generation, got.ReadmittedSeq)
	}
}

func TestAHistoricalVerificationParkResumesOnItsPersonsListedTodoOnce(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-308"
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	for _, park := range []string{"backlog", "icebox"} {
		t.Run(park, func(t *testing.T) {
			w, client, _ := writeBoard(t, "todo", 2, nil, nil)
			putOutboxIssue(t, w.pool, w.records, record.Issue{Key: key, Tree: key, Project: "CAPTURE", Title: key,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying,
				Generation: 1, Status: park, DispatchStatus: park, Rank: "A", HandedOver: true, LastDispatchSeq: 1})
			seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
				return openTreeTx(ctx, tx, "CAPTURE", key)
			})
			summary := dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2}
			client.listed = []dispatch.IssueSummary{summary}
			todo := nativeStatusMove(key, 2, person, "todo", nil)
			client.logs[key] = []json.RawMessage{todo}
			w.dispatch = &nativeStopBoard{
				Client: client,
				events: map[int64]json.RawMessage{1002: todo},
				rows: map[string]dispatch.Issue{key: {Key: key, Project: "CAPTURE", Title: key, Status: "todo",
					Rank: "A", HandedOver: true, LastSeq: 2, ResolvedRepo: "acme/widgets"}},
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "CAPTURE", Open: true, Status: "todo", Labeled: true, Revision: 2}
			queue, err := newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: snapshot}, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			life, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			w.taskIssues, w.life, queue.life = queue, life, life
			queue.lifecycleHandlers = append(admit.Handlers(w.records, "CAPTURE", w.engine, w.admission),
				applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
					if moved, ok := fact.(intake.DispatchIssue); ok && moved.Key == key && moved.Seq == 2 && moved.DispatchUser() != person.ID {
						return intake.Result{}, fmt.Errorf("the Todo at sequence 2 is attributed to %q, want %q", moved.DispatchUser(), person.ID)
					}
					return intake.Result{}, nil
				}))
			for range 2 {
				if err := w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the historical root's listing replay to settle", func() bool {
					queue.mu.Lock()
					defer queue.mu.Unlock()
					return len(queue.issues) == 0
				})
				root := readIssue(t, w.pool, key)
				var resumes int
				if err := w.pool.QueryRow(t.Context(), `select count(*) from flow_runs where issue=$1 and began_by='resume'`, key).Scan(&resumes); err != nil {
					t.Fatal(err)
				}
				if root.Status != "in_progress" || root.DispatchStatus != "todo" || root.LastDispatchSeq != 2 || resumes != 1 {
					t.Fatalf("listed person Todo left historical %s root at %s (Dispatch %s), sequence %d, resumes %d; want one resume at sequence 2",
						park, root.Status, root.DispatchStatus, root.LastDispatchSeq, resumes)
				}
			}
		})
	}
}

func TestALostVerifiedChildCloseIsTakenOnceFromTheCurrentWorkflowRead(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
	closed := json.RawMessage(fmt.Sprintf(`{"id":2,"seq":2,"type":"issue.closed","issue_key":%q,"created_at":%q,"actor":{"kind":%q,"id":%q},`+
		`"payload":{"key":%q,"parent":%q,"status":"done","closed_at":%q,"close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`,
		writeChild, at.Format(time.RFC3339), daemon.Kind, daemon.ID, writeChild, writeRoot, at.Format(time.RFC3339)))
	w, client, _ := writeBoard(t, record.DoneStatus, 2, []json.RawMessage{closed}, nil)
	under := writeRoot
	client.issues = map[string]dispatch.Issue{writeChild: {Key: writeChild, Project: "CAPTURE", Title: writeChild, Status: record.DoneStatus,
		Rank: "B", Parent: &under, ResolvedRepo: "acme/widgets", LastSeq: 2}}
	snapshot := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Status: record.DoneStatus, Revision: 2,
		Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"},
		People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: record.DoneStatus, IssueRevision: 2,
			Changed: &dispatch.WorkflowPeopleSource{EventID: 2, Sequence: 2, At: at, Actor: daemon}}}}
	queue, err := newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: snapshot},
		func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.lifecycleHandlers = life, admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life
	for _, read := range []string{"the first read after the lost close", "a second read"} {
		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: writeChild, Revision: 2}); err != nil {
			t.Fatalf("%s of %s: %v", read, writeChild, err)
		}
		got := readIssue(t, w.pool, writeChild)
		applied, err := store.ReadOnly(t.Context(), w.pool, "count the applied close", func(ctx context.Context, tx pgx.Tx) (int, error) {
			var n int
			err := tx.QueryRow(ctx, `select count(*) from processed_events where source = 'dispatch'`).Scan(&n)
			return n, err
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.Phase != phase.Done || got.Status != record.DoneStatus || got.LastDispatchSeq != 2 || got.Generation != 2 || applied != 1 {
			t.Fatalf("after %s %s stands at %s/%s, sequence %d, generation %d, its close applied %d times: want it closed once at its verified close (sequence 2)",
				read, writeChild, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, applied)
		}
	}
}

// A listing must decide the last todo when the issue worker cannot take it.
// An earlier stop still belongs to the worker and must hold through the final todo.
func TestListedTodoSettlesPastEventsTheWorkerCannotTake(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-agent"}
	rootDaemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(nativeReadmitKey)}
	for _, tc := range []struct {
		name            string
		phase           phase.Phase
		firstActor      dispatch.Actor
		firstStatus     string
		wantGeneration  uint64
		wantEarlierStop bool
	}{
		{"done root after a session's in_progress", phase.Done, session, "in_progress", 2, false},
		{"done root after the daemon's testing", phase.Done, rootDaemon, "testing", 2, false},
		{"verifying root after a session's in_progress", phase.Verifying, session, "in_progress", 2, false},
		{"verifying root after the daemon's testing", phase.Verifying, rootDaemon, "testing", 2, false},
		{"verifying root after a person's backlog", phase.Verifying, person, "backlog", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const listed = 6
			events := []json.RawMessage{
				nativeStatusMove(nativeReadmitKey, 5, tc.firstActor, tc.firstStatus, nil),
				nativeStatusMove(nativeReadmitKey, listed, session, "todo", nil),
			}
			r := newNativeReadmitRig(t, events, nil)
			summary := dispatch.IssueSummary{Key: nativeReadmitKey, Title: nativeReadmitKey, Status: "todo", Rank: "A",
				HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: listed}
			r.client.issues = map[string]dispatch.Issue{nativeReadmitKey: {
				Key: nativeReadmitKey, Project: "LEGION", Title: nativeReadmitKey, Status: "todo", Rank: "A",
				HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: listed,
			}}
			r.client.listed = []dispatch.IssueSummary{summary}
			r.w.dispatch = heldChildLog{r.client}
			root := r.issue()
			root.LastDispatchSeq = 4
			if tc.phase == phase.Verifying {
				entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
				wait, err := json.Marshal(record.StoredWait{Entered: entered, EnteredGeneration: 1,
					Checks: []record.WaitCheck{{ID: "c-root", When: "merge", Answer: "no result", Since: entered}}})
				if err != nil {
					t.Fatal(err)
				}
				root.Phase, root.Status, root.DispatchStatus = phase.Verifying, "testing", "in_progress"
				root.CloseWaitSince, root.CloseWait = &entered, wait
			}
			putOutboxIssue(t, r.w.pool, r.w.records, root)
			r.queue.client = missedCancellationSnapshots{snapshot: dispatch.WorkflowSnapshot{
				Issue: nativeReadmitKey, Project: "LEGION", Open: true, Status: "todo", Revision: listed,
				Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
			}}
			list := func(pass int) {
				t.Helper()
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatal(err)
				}
				if _, err := r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("listed-with-skipped-move-%d", pass),
					intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			checkListedTodoStopsReoffering(t, r.w, r.queue, nativeReadmitKey, listed, tc.wantGeneration, tc.wantEarlierStop, list)
		})
	}
	t.Run("child after the daemon's in_progress and todo", func(t *testing.T) {
		t.Parallel()
		daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
		r := newProbeRig(t, "in_progress", []probeMove{
			{seq: 5, by: daemon, status: "in_progress"},
			{seq: 6, by: daemon, status: "todo"},
		}, nil)
		checkListedTodoStopsReoffering(t, r.w, r.queue, writeChild, 6, 2, false, func(int) {
			listedTodoRig{t: t, w: r.w, queue: r.queue, seq: 6}.listed()
		})
	})
}

func checkListedTodoStopsReoffering(t *testing.T, w *workflowRuntime, queue *taskIssueQueue, key string,
	revision int64, generation uint64, earlierStop bool, list func(int),
) {
	t.Helper()
	for pass := range 2 {
		ready := make(chan struct{})
		queue.ready = ready
		list(pass)
		queue.mu.Lock()
		offered := queue.issues[key] != nil
		queue.mu.Unlock()
		close(ready)
		testwait.Eventually(t, "the issue worker finishes the listed history", func() bool {
			queue.mu.Lock()
			defer queue.mu.Unlock()
			return len(queue.issues) == 0
		})
		if offered != (earlierStop && pass == 0) {
			t.Errorf("listing %d offered replay = %t, want %t", pass+1, offered, earlierStop && pass == 0)
		}
		got := readIssue(t, w.pool, key)
		if earlierStop && (got.StoppedBy != key || got.StopSeq != revision-1) {
			t.Errorf("after listing %d the person's stop stands at %d by %q, want %d by %s",
				pass+1, got.StopSeq, got.StoppedBy, revision-1, key)
		}
		if got.Generation != generation || (!earlierStop || pass == 1) && got.LastDispatchSeq != revision {
			t.Errorf("after listing %d %s stands at generation %d and sequence %d, want generation %d and sequence %d",
				pass+1, key, got.Generation, got.LastDispatchSeq, generation, revision)
		}
	}
}

func TestAListingReadmitsARootAfterASupersededTodo(t *testing.T) {
	t.Parallel()
	const listed = 7
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-agent"}
	r := newNativeReadmitRig(t, []json.RawMessage{
		nativeStatusMove(nativeReadmitKey, 5, person, "todo", nil),
		nativeStatusMove(nativeReadmitKey, 6, session, "in_progress", nil),
		nativeStatusMove(nativeReadmitKey, listed, session, "todo", nil),
	}, nil)
	summary := dispatch.IssueSummary{Key: nativeReadmitKey, Title: nativeReadmitKey, Status: "todo", Rank: "A",
		HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: listed}
	r.client.listed = []dispatch.IssueSummary{summary}
	r.client.issues = map[string]dispatch.Issue{nativeReadmitKey: {
		Key: nativeReadmitKey, Project: "LEGION", Title: nativeReadmitKey, Status: "todo", Rank: "A",
		HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: listed,
	}}
	r.w.dispatch = heldChildLog{r.client}
	root := r.issue()
	entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	wait, err := json.Marshal(record.StoredWait{Entered: entered, EnteredGeneration: 1,
		Checks: []record.WaitCheck{{ID: "c-root", When: "merge", Answer: "no result", Since: entered}}})
	if err != nil {
		t.Fatal(err)
	}
	root.LastDispatchSeq = 4
	root.Phase, root.Status, root.DispatchStatus = phase.Verifying, "testing", "in_progress"
	root.CloseWaitSince, root.CloseWait = &entered, wait
	putOutboxIssue(t, r.w.pool, r.w.records, root)
	r.queue.client = missedCancellationSnapshots{snapshot: dispatch.WorkflowSnapshot{
		Issue: nativeReadmitKey, Project: "LEGION", Open: true, Status: "todo", Revision: listed,
		Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
	}}

	// Allow the listing to leave earlier events to the worker. A second listing must settle
	// the last todo even if the worker skipped an earlier move.
	ready := make(chan struct{})
	r.queue.ready = ready
	close(ready)
	for pass := range 2 {
		if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
			t.Fatal(err)
		}
		if _, err := r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("after-superseded-todo-%d", pass),
			intake.OwedPass{Since: time.Now()}); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the issue worker finishes without a replay retry", func() bool {
			r.queue.mu.Lock()
			defer r.queue.mu.Unlock()
			return len(r.queue.issues) == 0 && len(r.queue.retryReplays) == 0
		})
	}
	got := r.issue()
	if got.Generation != 2 || got.ReadmittedSeq != listed || got.LastDispatchSeq != listed || got.StoppedBy != "" {
		t.Fatalf("after two listings the root stands at generation %d, readmitted at %d, cursor %d, stopped by %q; want generation 2 at todo %d",
			got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.StoppedBy, listed)
	}
}

func TestAListingReadmitsAnUnboundChildAfterASupersededTodo(t *testing.T) {
	t.Parallel()
	const listed = 7
	session := dispatch.Actor{Kind: "session", ID: "ses-agent"}
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
	r := newProbeRig(t, "in_progress", []probeMove{
		{seq: 5, by: session, status: "todo"},
		{seq: 6, by: session, status: "in_progress"},
		{seq: listed, by: daemon, status: "todo"},
	}, nil)
	r.snaps.snapshot.Parent = nil
	for range 2 {
		r.listing(listed)
	}
	got := readIssue(t, r.w.pool, writeChild)
	if got.Generation != 2 || got.ReadmittedSeq != listed || got.LastDispatchSeq != listed || got.StoppedBy != "" {
		t.Fatalf("after two listings the unbound child stands at generation %d, readmitted at %d, cursor %d, stopped by %q; want generation 2 at todo %d",
			got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.StoppedBy, listed)
	}
}

// A listing can read a todo before Dispatch stores a stop after it. The last listed move applies as
// its own notification does, so the worker also takes the stop stored after the listing.
func TestAListedReplayTakesAStopStoredAfterTheListing(t *testing.T) {
	t.Parallel()
	const listed = 6
	parent := writeRoot
	child := record.Issue{Key: writeChild, Parent: &parent, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "todo", Rank: "B",
		LastDispatchSeq: 4, TodoMoveSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
	session := dispatch.Actor{Kind: "session", ID: "ses-agent"}
	r := newListedProofRig(t, []json.RawMessage{
		listedProofMove(5, daemon, "in_progress", false),
		listedProofMove(listed, session, "todo", false),
		listedProofNotice(listed+1, 9),
	}, child, liveProofRoot())
	// The worker reads the issue at 7, after Dispatch stored the stop notice that the listing at 6 did not see.
	r.snaps.at(listed+1, false)
	listAndWaitForReplay(t, listedTodoRig{t: t, w: r.w, queue: r.queue, seq: listed}, 2)
	got := r.child()
	t.Logf("after the replay %s stands at generation %d, readmitted at %d, cursor %d, stopped by %q at %d",
		writeChild, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.StoppedBy, got.StopSeq)
	if got.StoppedBy != listedProofSource || got.StopSeq != listed+1 {
		t.Fatalf("after the replay of the history listed at %d, %s is stopped by %q at %d; want the stop of %s stored at %d",
			listed, writeChild, got.StoppedBy, got.StopSeq, listedProofSource, listed+1)
	}
}

func TestAListingCannotSpendARunningChildsTodo(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"listing first", "event first", "event replay", "older todo after a stop", "session todo"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			parent := writeRoot
			person := dispatch.Actor{Kind: "user", ID: "a-person"}
			actor := person
			if order == "session todo" {
				actor = dispatch.Actor{Kind: "session", ID: "ses_worker"}
			}
			todo := nativeStatusMove(writeChild, 2, actor, "todo", map[string]any{
				"parent": parent, "rank": "B", "labels": []string{}, "blocked_by": []string{"CAPTURE-999"},
			})
			events := []json.RawMessage{todo}
			if order == "older todo after a stop" {
				events = append(events, nativeStatusMove(writeChild, 3, person, "backlog", map[string]any{
					"parent": parent, "rank": "B", "labels": []string{},
				}))
			}
			w, _, logs := writeBoard(t, "todo", 2, events, nil)
			putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: parent, Project: "CAPTURE",
				Title: writeChild, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "in_progress",
				DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			snapshot := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Status: "todo", Revision: 2,
				Parent: &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/child"}}
			queue, err := newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: snapshot},
				func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			queue.life, queue.ready, queue.lifecycleHandlers = ctx, make(chan struct{}), admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
			w.taskIssues, w.life = queue, ctx
			r := listedTodoRig{t: t, w: w, queue: queue, todo: snapshot, seq: snapshot.Revision}
			nextRun := func(when string) {
				t.Helper()
				got := readIssue(t, w.pool, writeChild)
				if got.Status != "todo" || got.LastDispatchSeq != 2 || got.Generation != 2 ||
					got.ReadmittedSeq != 2 || got.Tree != parent || got.StoppedBy != "" {
					t.Errorf("%s, want generation 2 from todo 2: %+v\n%s", when, got, logs.String())
				}
			}
			switch order {
			case "listing first":
				r.listed()
				nextRun("after the listing")
				r.todoEvent()
			case "event first":
				r.todoEvent()
				nextRun("after the event")
				r.listed()
			case "event replay":
				r.todoEvent()
				nextRun("after the first delivery")
				r.todoEvent()
			case "session todo":
				r.listed()
				r.todoEvent()
			case "older todo after a stop":
				stopped := snapshot
				stopped.Status, stopped.Revision = "backlog", 3
				if _, err := queue.applyLifecycle(ctx, stopped, nativeLifecycleHint(writeChild, 3), w.dispatch.IssueEvent); err != nil {
					t.Fatalf("apply the child's backlog at sequence 3: %v", err)
				}
				before := readIssue(t, w.pool, writeChild)
				if before.StoppedBy != writeChild || before.StopSeq != 3 || before.Generation != 1 {
					t.Fatalf("the stop must hold the first generation: %+v", before)
				}
				r.todoEvent()
			}
			got := readIssue(t, w.pool, writeChild)
			id := intake.DispatchEventID(1002)
			applied, err := intake.Applied(ctx, w.pool, "dispatch", []string{id})
			if err != nil {
				t.Fatal(err)
			}
			switch order {
			case "session todo":
				if got.Status != "in_progress" || got.LastDispatchSeq != 2 || got.Generation != 1 ||
					got.ReadmittedSeq != 0 || got.StoppedBy != "" || !applied[id] {
					t.Fatalf("the worker's todo must keep generation 1: %+v, event processed=%t\n%s", got, applied[id], logs.String())
				}
			case "older todo after a stop":
				if got.Status != "backlog" || got.StoppedBy != writeChild || got.StopSeq != 3 ||
					got.LastDispatchSeq != 3 || got.Generation != 1 || got.ReadmittedSeq != 0 || !applied[id] {
					t.Fatalf("todo 2 after stop 3 must leave the child held at generation 1: %+v, event processed=%t\n%s", got, applied[id], logs.String())
				}
			default:
				nextRun("after both operations")
				if !applied[id] {
					t.Fatal("todo 2 was not recorded as processed")
				}
			}
		})
	}
}

func showListedProofRoot(r listedProofRig, seq int64) dispatch.IssueSummary {
	listed := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B",
		HandedOver: true, LastSeq: seq}
	issue := listed.Issue()
	issue.Project = "CAPTURE"
	board := r.w.dispatch.(listedProofLog)
	board.issues = map[string]dispatch.Issue{writeChild: issue}
	r.snaps.snapshot.Parent = nil
	r.snaps.at(seq, true)
	return listed
}

func TestAClosedRootReadmitsFromItsListedTodoAcrossAHistoryGap(t *testing.T) {
	t.Parallel()
	move := func(seq int64, status string, changed ...string) json.RawMessage {
		if len(changed) == 0 {
			changed = []string{"status"}
		}
		return nativeStatusMove(writeChild, seq, dispatch.Actor{Kind: "user", ID: "a-person"}, status,
			map[string]any{"rank": "B", "labels": []string{dispatch.LegionLabel}, "changed": changed})
	}
	closed := move(3, record.DoneStatus)
	for _, tc := range []struct {
		name       string
		log        []json.RawMessage
		last, todo int64
	}{
		{"whole: edit, todo", []json.RawMessage{closed, move(4, record.DoneStatus, "title"), move(5, "todo")}, 5, 5},
		{"gap: -, todo", []json.RawMessage{closed, move(5, "todo")}, 5, 5},
		{"whole: edit, in_progress, todo", []json.RawMessage{closed, move(4, record.DoneStatus, "title"), move(5, "in_progress"), move(6, "todo")}, 6, 6},
		{"gap: -, in_progress, todo", []json.RawMessage{closed, move(5, "in_progress"), move(6, "todo")}, 6, 6},
		{"gap: in_progress, -, todo", []json.RawMessage{closed, move(4, "in_progress"), move(6, "todo")}, 6, 6},
		{"whole: in_progress, todo, edit, edit", []json.RawMessage{closed, move(4, "in_progress"), move(5, "todo"), move(6, "todo", "title"), move(7, "todo", "title")}, 7, 5},
		{"gap: in_progress, todo, -, edit", []json.RawMessage{closed, move(4, "in_progress"), move(5, "todo"), move(7, "todo", "title")}, 7, 5},
		{"gap: -, backlog, todo", []json.RawMessage{closed, move(5, "backlog"), move(6, "todo")}, 6, 6},
		{"gap at cursor: reopen, in_progress, todo", []json.RawMessage{move(4, "todo", "status", "closed_at"), move(5, "in_progress"), move(6, "todo")}, 6, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := closedWriteChild()
			root.Tree, root.Parent, root.DispatchStatus, root.LastDispatchSeq = writeChild, nil, record.DoneStatus, 3
			root.ReadmittedSeq, root.ReadmittedGeneration, root.HandedOver = 2, root.Generation, true
			r := newListedProofRig(t, tc.log, root)
			summary := showListedProofRoot(r, tc.last)
			idle := func() {
				testwait.Eventually(t, "the issue worker is idle", func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return len(r.queue.issues) == 0
				})
			}
			for pass := range 6 {
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("listing %d: %v", pass+1, err)
				}
				idle()
				if _, err := r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("listed-root-gap-%d", pass), intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatalf("admission after listing %d: %v", pass+1, err)
				}
				idle()
				r.queue.retry(t.Context())
				idle()
			}
			got := r.child()
			if got.Generation != root.Generation+1 || got.ReadmittedSeq != tc.todo || got.StoppedBy != "" {
				t.Fatalf("listed root after the person's todo: phase=%s generation=%d cursor=%d readmitted=%d stopped by %q; want generation %d readmitted at %d with no stop",
					got.Phase, got.Generation, got.LastDispatchSeq, got.ReadmittedSeq, got.StoppedBy, root.Generation+1, tc.todo)
			}
		})
	}
}

type listedStatusReadOutage struct {
	listedProofLog
	unavailable atomic.Bool
}

func (d *listedStatusReadOutage) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	if issue == writeChild && d.unavailable.Load() {
		return dispatch.EventPage{}, &dispatch.TransientError{Err: errors.New("Dispatch event pages are temporarily unavailable")}
	}
	return d.listedProofLog.EventsPage(ctx, issue, after)
}

func TestAListedStatusReplayRetriesATransientEventPageRead(t *testing.T) {
	t.Parallel()
	move := func(seq int64, status string, changed string) json.RawMessage {
		return nativeStatusMove(writeChild, seq, listedProofPerson, status,
			map[string]any{"rank": "B", "labels": []string{dispatch.LegionLabel}, "changed": []string{changed}})
	}
	root := closedWriteChild()
	root.Tree, root.Parent, root.DispatchStatus, root.LastDispatchSeq = writeChild, nil, record.DoneStatus, 3
	root.ReadmittedSeq, root.ReadmittedGeneration, root.HandedOver = 2, root.Generation, true
	events := []json.RawMessage{move(3, record.DoneStatus, "status"), move(4, record.DoneStatus, "title"),
		move(5, "in_progress", "status"), move(6, "todo", "status")}
	r := newListedProofRig(t, events, root)
	listed := []dispatch.IssueSummary{showListedProofRoot(r, 6)}
	dispatchLog := &listedStatusReadOutage{listedProofLog: r.w.dispatch.(listedProofLog)}
	dispatchLog.unavailable.Store(true)
	r.w.dispatch = dispatchLog
	if err := r.w.reconcileTaskAdmission(t.Context(), listed, false); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the temporary failure to leave the ordered replay owed", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.retryReplays) == 1 && r.queue.retryReplays[0].ordered
	})
	if got := r.child(); got.Generation != root.Generation || slotHeld(t, r.w.pool, writeChild) {
		t.Fatalf("while event pages are unavailable the listed root changed: %+v", got)
	}
	dispatchLog.unavailable.Store(false)
	r.queue.retry(t.Context())
	testwait.Eventually(t, "the retried replay to finish", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		_, held := r.queue.statusReplayRelists[writeChild]
		return !held && len(r.queue.issues) == 0
	})
	if err := r.w.reconcileTaskAdmission(t.Context(), listed, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.w.applyOwedAdmissionPass(t.Context(), "listed-root-retry", intake.OwedPass{Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := r.child(); got.Generation != root.Generation+1 || got.ReadmittedSeq != 6 || got.StoppedBy != "" {
		t.Fatalf("the retried todo did not re-admit the root once: %+v", got)
	}
}

type listedLinkedRootBoard struct{ *xpBoard }

func (b listedLinkedRootBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	issue, err := b.xpBoard.IssueRow(ctx, key)
	if err == nil {
		issue.Project, _, _ = strings.Cut(key, "-")
	}
	return issue, err
}

func (b listedLinkedRootBoard) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	listed, err := b.ListIssues(ctx, project, nil)
	return rankFromListing(project, returned, starting, holding, waiting, listed), err
}

func TestALinkedRootReadmitsOnTheTodoAfterItsParentsStop(t *testing.T) {
	t.Parallel()
	const parent = "LEGION-541"
	const filler = "LEGION-543"
	for _, tc := range []struct {
		verified bool
		history  string
	}{
		{},
		{verified: true},
		{history: "edit_after_todo"},
		{history: "progress_before_stop"},
	} {
		verified := tc.verified
		for _, queued := range []bool{false, true} {
			name := fmt.Sprintf("verified=%t/queued=%t", verified, queued)
			if tc.history != "" {
				name += "/" + tc.history
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newXPRig(t, xpShape{})
				board := listedLinkedRootBoard{r.board}
				r.w.dispatch, r.queue.client = board, board
				settle := func() {
					for range 6 {
						r.settle()
						switch {
						case r.w.owesIssueReconcile():
							r.w.reconcileOwed(t.Context())
						case r.queue.owesRetry():
							r.queue.retry(t.Context())
						default:
							return
						}
					}
					r.settle()
				}
				admit := func() {
					r.pass()
					drainFixtureRank(t, r.pool, r.w.admission, board, r.w.handlers...)
					settle()
				}
				exec := func(query string, args ...any) {
					t.Helper()
					if _, err := r.pool.Exec(t.Context(), query, args...); err != nil {
						t.Fatal(err)
					}
				}
				r.board.put(parent, "in_progress", "", true)
				r.board.mu.Lock()
				r.board.issues[xpRoot].parent = parent
				r.board.mu.Unlock()
				exec(`update issues set parent = $2, handout_seq = last_dispatch_seq where key = $1`, xpRoot, parent)
				putOutboxIssue(t, r.pool, r.w.records, record.Issue{Key: parent, Tree: parent, Project: "LEGION", Title: parent,
					Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1,
					Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1, HandedOver: true})
				exec(`insert into slots (issue, index, admitted_at) values ($1, 1, now())`, parent)
				exec(`update issues set handout_seq = last_dispatch_seq where key = $1`, parent)
				if queued {
					exec(`delete from slots where issue = $1`, xpRoot)
					exec(`delete from claims where issue = $1`, xpRoot)
					exec(`delete from issues where key = $1`, xpRoot)
					putOutboxIssue(t, r.pool, r.w.records, record.Issue{Key: xpRoot, Tree: xpRoot, Parent: record.ParentOf(parent), Project: "LEGION", Title: xpRoot,
						Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Admitted, Generation: 1,
						Status: "todo", DispatchStatus: "todo", Rank: "C", LastDispatchSeq: 1, HandedOver: true})
					putOutboxIssue(t, r.pool, r.w.records, record.Issue{Key: filler, Tree: filler, Project: "LEGION", Title: filler,
						Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1,
						Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1, HandedOver: true})
					exec(`insert into slots (issue, index, admitted_at) values ($1, 0, now())`, filler)
					exec(`update issues set handout_seq = last_dispatch_seq where key = $1`, filler)
					r.board.put(filler, "in_progress", "", true)
					r.board.setStatus(xpRoot, "todo")
				}
				if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
					approved := 1
					if err := r.w.records.PutGate(ctx, tx, record.DesignGate{Issue: parent, Step: record.DesignStepSpec,
						ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
						return err
					}
					if err := openTreeTx(ctx, tx, "LEGION", parent); err != nil {
						return err
					}
					if !queued {
						return openTreeTx(ctx, tx, "LEGION", xpRoot)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				showRoot := func(status, kind string, actor dispatch.Actor, changed []string, details map[string]any) intake.IssueHint {
					r.board.setStatus(xpRoot, status)
					payload := map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y", "resolved_repo": gcRepo, "status": status,
						"labels": []string{dispatch.LegionLabel}, "changed": changed, "parent": parent, "ancestors": []string{parent}}
					for key, value := range details {
						payload[key] = value
					}
					hint := r.board.store(xpRoot, kind, actor, payload)
					hint.Lifecycle = kind == "issue.updated" && status == "todo"
					return hint
				}
				closeActor := gcPerson
				closeFields := map[string]any{"disposition": "ordinary", "request_id": nil}
				if verified {
					closeActor = dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(xpRoot)}
					closeFields = map[string]any{"disposition": "verified", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}
				}
				closed := showRoot(record.DoneStatus, "issue.closed", closeActor, []string{"status", "closed_at"},
					map[string]any{"closed_at": time.Now().UTC().Truncate(time.Microsecond), "close": closeFields})
				r.read(closed)
				settle()
				admit()
				before := r.issue()
				if before.Phase != phase.Done || before.LastDispatchSeq != 2 || (before.ClosedOnChecksAt != nil) != verified {
					t.Fatalf("premise: the root has not recorded its close at revision 2: %+v", before)
				}
				first := showRoot("todo", "issue.updated", gcPerson, []string{"status", "closed_at"}, map[string]any{"closed_at": nil})
				noticeSeq, progressSeq := int64(4), int64(5)
				var progress intake.IssueHint
				if tc.history == "progress_before_stop" {
					progress = showRoot("in_progress", "issue.updated", gcPerson, []string{"status"}, nil)
					noticeSeq, progressSeq = 5, 4
				}
				r.board.setStatus(parent, "backlog")
				park := r.board.store(parent, "issue.updated", gcPerson, map[string]any{"key": parent, "title": parent, "rank": "A", "resolved_repo": gcRepo,
					"status": "backlog", "labels": []string{dispatch.LegionLabel}, "changed": []string{"status"}, "parent": nil, "ancestors": []string{}})
				notice := r.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": parent, "by_seq": park.Revision, "cause": "backlog"})
				if tc.history != "progress_before_stop" {
					progress = showRoot("in_progress", "issue.updated", gcPerson, []string{"status"}, nil)
				}
				last := showRoot("todo", "issue.updated", gcPerson, []string{"status"}, nil)
				if first.Revision != 3 || notice.Revision != noticeSeq || progress.Revision != progressSeq || last.Revision != 6 {
					t.Fatalf("premise: root events occupy revisions %d, %d, %d and %d, want 3, %d, %d and 6",
						first.Revision, notice.Revision, progress.Revision, last.Revision, noticeSeq, progressSeq)
				}
				if tc.history == "edit_after_todo" {
					edit := showRoot("todo", "issue.updated", gcPerson, []string{"title"}, map[string]any{"title": "A new title"})
					if edit.Revision != 7 {
						t.Fatalf("premise: latest title edit at revision %d, want 7", edit.Revision)
					}
				}
				r.read(first)
				settle()
				afterNotice := r.issue()
				t.Logf("after delivering only todo 3: phase=%s generation=%d cursor=%d readmitted=%d stopped by %q",
					afterNotice.Phase, afterNotice.Generation, afterNotice.LastDispatchSeq, afterNotice.ReadmittedSeq, afterNotice.StoppedBy)
				if queued {
					exec(`delete from slots where issue = $1`, filler)
					exec(`delete from issues where key = $1`, filler)
					r.board.setStatus(filler, record.DoneStatus)
				}
				rows, err := board.ListIssues(t.Context(), "LEGION", nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.w.reconcileTaskAdmission(t.Context(), rows, false); err != nil {
					t.Fatal(err)
				}
				settle()
				admit()
				admit()
				got := r.issue()
				if got.Generation != before.Generation+1 || got.ReadmittedSeq != 6 || got.StoppedBy != "" || !r.slotted() {
					t.Fatalf("the linked root after the last todo was listed: phase=%s generation=%d cursor=%d readmitted=%d stopped by %q slotted=%t; want generation %d readmitted at 6 with a slot and no stop",
						got.Phase, got.Generation, got.LastDispatchSeq, got.ReadmittedSeq, got.StoppedBy, r.slotted(), before.Generation+1)
				}
			})
		}
	}
}

func TestAPersonCanParkARootThatAListingReadmittedAcrossAHistoryGapWithoutLifecycleSnapshot(t *testing.T) {
	t.Parallel()
	move := func(seq int64, status, changed string) json.RawMessage {
		return nativeStatusMove(writeChild, seq, listedProofPerson, status,
			map[string]any{"rank": "B", "labels": []string{dispatch.LegionLabel}, "changed": []string{changed}})
	}
	for _, gap := range []bool{false, true} {
		t.Run(fmt.Sprintf("gap %t", gap), func(t *testing.T) {
			t.Parallel()
			events := []json.RawMessage{move(3, record.DoneStatus, "status"), move(4, "in_progress", "status"), move(5, "todo", "status")}
			if !gap {
				events = append(events, move(6, "todo", "title"))
			}
			events = append(events, move(7, "todo", "title"), move(8, "backlog", "status"))
			root := closedWriteChild()
			root.Tree, root.Parent, root.DispatchStatus, root.LastDispatchSeq = writeChild, nil, record.DoneStatus, 3
			root.ReadmittedSeq, root.ReadmittedGeneration, root.HandedOver = 2, root.Generation, true
			r := newListedProofRig(t, events, root)
			r.w.dispatch = listedParkGapBoard{listedProofLog: r.w.dispatch.(listedProofLog), snaps: r.snaps}
			r.snaps.snapshot.Parent = nil
			idle := func() {
				testwait.Eventually(t, "the issue worker is idle", func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return len(r.queue.issues) == 0
				})
			}
			show := func(status string, seq int64) dispatch.IssueSummary {
				r.snaps.at(seq, true)
				r.snaps.mu.Lock()
				r.snaps.snapshot.Status = status
				r.snaps.mu.Unlock()
				return dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: status, Rank: "B",
					HandedOver: true, LastSeq: seq}
			}
			list := func(summary dispatch.IssueSummary, pass int) {
				t.Helper()
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("listing %s at %d: %v", summary.Status, summary.LastSeq, err)
				}
				idle()
				if _, err := r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("root-park-%s-%d", summary.Status, pass),
					intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatalf("admission after listing %s: %v", summary.Status, err)
				}
				r.queue.retry(t.Context())
				idle()
			}
			for pass := range 3 {
				list(show("todo", 7), pass)
			}
			before := r.child()
			if before.Generation != root.Generation+1 || before.Status != "todo" || before.StoppedBy != "" {
				t.Fatalf("premise: the listed todo must readmit the root before the park: phase=%s generation=%d status=%s cursor=%d stopped by %q",
					before.Phase, before.Generation, before.Status, before.LastDispatchSeq, before.StoppedBy)
			}
			var parkErr error
			for pass := range 3 {
				summary := show("backlog", 8)
				done := make(chan error, 1)
				if !r.queue.offer(t.Context(), nativeLifecycleHint(writeChild, 8), func(err error) { done <- err }) {
					t.Fatal("the issue worker refused the park delivery")
				}
				parkErr = testwait.Receive(t, "the worker answers the park", done)
				idle()
				list(summary, pass)
			}
			got := r.child()
			if parkErr != nil || got.Status != "backlog" || got.StoppedBy != writeChild || got.StopSeq != 8 ||
				got.LastDispatchSeq != 8 || got.Generation != before.Generation {
				t.Fatalf("the park at revision 8 must hold the readmitted root: phase=%s generation=%d status=%s cursor=%d stopped by %q at %d, worker answered %v",
					got.Phase, got.Generation, got.Status, got.LastDispatchSeq, got.StoppedBy, got.StopSeq, parkErr)
			}
			t.Logf("generation %d went from %s to %s, cursor %d, stopped by %q at %d",
				got.Generation, before.Status, got.Status, got.LastDispatchSeq, got.StoppedBy, got.StopSeq)
		})
	}
}

type listedParkGapBoard struct {
	listedProofLog
	snaps *listedProofSnapshots
}

func (b listedParkGapBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key != writeChild {
		return b.listedProofLog.IssueRow(ctx, key)
	}
	b.snaps.mu.Lock()
	defer b.snaps.mu.Unlock()
	return dispatch.Issue{Key: key, Project: "CAPTURE", Title: key, Status: b.snaps.snapshot.Status, Rank: "B",
		Labels: []string{dispatch.LegionLabel}, HandedOver: true, LastSeq: b.snaps.snapshot.Revision, ResolvedRepo: "acme/widgets"}, nil
}
