package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

func newProbeRig(t *testing.T, shown string, moves []probeMove, seed func(*record.Issue), factories ...listingTestConsumerFactory) heldChildRig {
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
	w, client, _ := writeBoard(t, "todo", last, log, nil, factories...)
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
			t.Error("the later notification reported success while the earlier replay was still owed")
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

func TestAListingReadmitsAClosedChildAfterAnInapplicableStop(t *testing.T) {
	t.Parallel()
	const listed = 7
	parent := writeRoot
	child := record.Issue{Key: writeChild, Parent: &parent, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B",
		LastDispatchSeq: 4, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
	r := newListedProofRig(t, []json.RawMessage{
		listedProofNotice(5, 9),
		listedProofMove(6, daemon, "in_progress", false),
		listedProofMove(listed, daemon, "todo", false),
	}, child, liveProofRoot())
	for range 2 {
		r.listing(listed, false)
	}
	got := r.child()
	if got.Generation != 2 || got.ReadmittedSeq != listed || got.LastDispatchSeq != listed || got.StoppedBy != "" {
		t.Fatalf("after two listings the closed child stands at generation %d, readmitted at %d, cursor %d, stopped by %q; want generation 2 at todo %d",
			got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.StoppedBy, listed)
	}
}

func TestListedTodoReplayRunsBeforeANotificationAlreadyReading(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-agent"}
	r := newProbeRig(t, "in_progress", []probeMove{
		{seq: 5, by: person, status: "todo"},
		{seq: 6, by: session, status: "in_progress"},
		{seq: 7, by: session, status: "todo"},
	}, nil)
	reading := make(chan context.Context, 1)
	paused, finishRead := context.WithCancel(t.Context())
	defer finishRead()
	var first atomic.Bool
	r.queue.prepare = func(ctx context.Context, _ string) error {
		if first.Swap(true) {
			return nil
		}
		reading <- ctx
		select {
		case <-paused.Done():
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if !r.queue.offer(t.Context(), nativeLifecycleHint(writeChild, 7), nil) {
		t.Fatal("the issue worker refused the later todo")
	}
	noticeCtx := testwait.Receive(t, "the later todo has entered the issue worker", reading)
	listedTodoRig{t: t, w: r.w, queue: r.queue, seq: 7}.listed()
	if err := noticeCtx.Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("the replay reservation leaves the earlier notification read with context error %v, want canceled", err)
	}
	finishRead()
	testwait.Eventually(t, "the issue worker finishes the notification and listed replay", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0 && len(r.queue.retryReplays) == 0
	})
	got := readIssue(t, r.w.pool, writeChild)
	if got.Generation != 2 || got.ReadmittedSeq != 5 || got.LastDispatchSeq != 7 {
		t.Fatalf("after replay beside the later todo the child stands at generation %d, readmitted at %d, cursor %d; want generation 2 from 5 at cursor 7",
			got.Generation, got.ReadmittedSeq, got.LastDispatchSeq)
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

func TestAListingSettlesAReplayedTodoAfterATitleEdit(t *testing.T) {
	t.Parallel()
	const todo, edited int64 = 7, 8
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-agent"}
	r := newNativeReadmitRig(t, []json.RawMessage{
		nativeStatusMove(nativeReadmitKey, 5, person, "todo", nil),
		nativeStatusMove(nativeReadmitKey, 6, session, "in_progress", nil),
		nativeStatusMove(nativeReadmitKey, todo, session, "todo", nil),
	}, nil)
	root := r.issue()
	root.LastDispatchSeq = 4
	root.Phase, root.Status, root.DispatchStatus = phase.Verifying, "testing", "in_progress"
	entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	wait, err := json.Marshal(record.StoredWait{Entered: entered, EnteredGeneration: 1,
		Checks: []record.WaitCheck{{ID: "c-root", When: "merge", Answer: "no result", Since: entered}}})
	if err != nil {
		t.Fatal(err)
	}
	root.CloseWaitSince, root.CloseWait = &entered, wait
	putOutboxIssue(t, r.w.pool, r.w.records, root)
	r.w.dispatch = heldChildLog{r.client}
	ready := make(chan struct{})
	r.queue.ready = ready
	close(ready)
	list := func(seq int64, title string) {
		t.Helper()
		summary := dispatch.IssueSummary{Key: nativeReadmitKey, Title: title, Status: "todo", Rank: "A",
			HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: seq}
		r.client.listed = []dispatch.IssueSummary{summary}
		r.client.issues = map[string]dispatch.Issue{nativeReadmitKey: {
			Key: nativeReadmitKey, Project: "LEGION", Title: title, Status: "todo", Rank: "A",
			HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: seq,
		}}
		r.queue.client = missedCancellationSnapshots{snapshot: dispatch.WorkflowSnapshot{
			Issue: nativeReadmitKey, Project: "LEGION", Open: true, Status: "todo", Revision: seq,
			Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
		}}
		if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
			t.Fatal(err)
		}
		if _, err := r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("listed-title-edit-%d", seq),
			intake.OwedPass{Since: time.Now()}); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the issue worker settles the listed history", func() bool {
			r.queue.mu.Lock()
			defer r.queue.mu.Unlock()
			return len(r.queue.issues) == 0 && len(r.queue.retryReplays) == 0
		})
	}
	list(todo, nativeReadmitKey)
	const newTitle = "a newer title"
	r.client.logs[nativeReadmitKey] = append(r.client.logs[nativeReadmitKey],
		nativeStatusMove(nativeReadmitKey, edited, session, "todo", map[string]any{
			"title": newTitle, "changed": []string{"title"},
		}))
	list(edited, newTitle)
	got := r.issue()
	if got.Generation != 2 || got.ReadmittedSeq != todo || got.LastDispatchSeq != edited || got.Title != newTitle {
		t.Fatalf("after the title edit the root stands at generation %d, readmitted at %d, cursor %d, title %q; want generation 2 at todo %d and title %q at %d",
			got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.Title, todo, newTitle, edited)
	}
}

func TestListedTodoReplayKeepsAnEarlierRestartDuringALaterCommit(t *testing.T) {
	t.Parallel()
	const first, last int64 = 5, 7
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-agent"}
	r := newProbeRig(t, "in_progress", []probeMove{
		{seq: first, by: person, status: "todo"},
		{seq: 6, by: session, status: "in_progress"},
		{seq: last, by: session, status: "todo"},
	}, nil)
	ctx := testwait.Context(t)
	pool := r.w.pool
	later := nativeLifecycleHint(writeChild, last)
	earlierID, laterID := intake.DispatchEventID(1005), intake.DispatchEventID(later.Event)
	parent := writeRoot
	listing := intake.ListedIssue(dispatch.IssueSummary{Key: writeChild, Parent: &parent, Status: "todo", LastSeq: last})
	_, proof, err := r.w.listingProof(ctx, readIssue(t, pool, writeChild), listing, true)
	if err != nil || !proof.orderedReplay || len(proof.replay) < 2 || proof.replay[0].Event != 1005 || proof.replay[len(proof.replay)-1].Event != later.Event {
		t.Fatalf("the listing must offer both todo events in order: %+v, %v", proof, err)
	}

	// A deferred trigger waits only after PostgreSQL has received COMMIT for the later fact.
	for _, sql := range []string{
		`create function hold_later_todo_commit() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(3817, 7);
			return null;
		end $$`,
		`create constraint trigger hold_later_todo_commit after insert on processed_events
		deferrable initially deferred for each row
		when (new.source = 'dispatch' and new.event_id = 'dispatch-1007')
		execute function hold_later_todo_commit()`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid() from (select pg_advisory_xact_lock(3817, 7)) held`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	backend := make(chan int32, 1)
	r.queue.lifecycleHandlers = append(r.queue.lifecycleHandlers, taskLifecycleFactWrite(func(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
		issue, ok := fact.(intake.DispatchIssue)
		if !ok || issue.Key != writeChild || issue.Seq != last {
			return nil
		}
		var pid int32
		if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
			return err
		}
		select {
		case backend <- pid:
		default:
		}
		return nil
	}))

	notification := make(chan context.Context, 1)
	releaseReplay := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseReplay) })
	defer release()
	var started atomic.Bool
	r.queue.prepare = func(ctx context.Context, _ string) error {
		if !started.Swap(true) {
			notification <- ctx
			return nil
		}
		select {
		case <-releaseReplay:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	delivered := make(chan error, 1)
	if !r.queue.offer(ctx, later, func(err error) { delivered <- err }) {
		t.Fatal("the worker refused the later notification")
	}
	noticeCtx := testwait.Receive(t, "the later notification enters the issue worker", notification)
	pid := testwait.Receive(t, "the later fact reaches its PostgreSQL transaction", backend)
	testwait.Eventually(t, "the later fact waits in its COMMIT", func() bool {
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where pid = $1 and lower(query) = 'commit' and $2::int = any(pg_blocking_pids(pid)))`, pid, holderPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})

	r.w.replayListedEvents(ctx, proof.replay, intake.IssueHint{Issue: writeChild, Revision: last, Reload: true}, proof.orderedReplay)
	if err := noticeCtx.Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("reserving replay leaves the committing notification with context error %v, want canceled", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the committing notification returns to intake", delivered); err == nil {
		t.Error("the canceled notification completed successfully before replay")
	}
	seen, err := intake.Applied(ctx, pool, "dispatch", []string{laterID})
	if err != nil || !seen[laterID] {
		t.Fatalf("the notification's COMMIT must have landed before replay: receipt %v, %v", seen, err)
	}
	active := func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		state, found := r.queue.statusReplays[writeChild]
		return found && state.completed == 0
	}
	if !active() {
		t.Error("replay lost its reservation while the later committed notification returned")
	}

	release()
	testwait.Eventually(t, "the issue worker finishes ordered replay", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0 && len(r.queue.retryReplays) == 0
	})
	got := readIssue(t, pool, writeChild)
	seen, err = intake.Applied(ctx, pool, "dispatch", []string{earlierID, laterID})
	if err != nil {
		t.Fatal(err)
	}
	if active() || got.Generation != 2 || got.ReadmittedSeq != first || got.LastDispatchSeq != last || !seen[earlierID] || !seen[laterID] {
		t.Fatalf("after replay beside the committed later todo: generation %d, readmitted at %d, cursor %d, receipts %v, replay active %t; want generation 2 from 5 at 7 with both receipts and the reservation cleared",
			got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, seen, active())
	}
}

func TestJetStreamRedeliversALaterTodoUntilListedReplaySettles(t *testing.T) {
	t.Parallel()
	const first, last int64 = 5, 7
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-agent"}
	r := newProbeRig(t, "in_progress", []probeMove{
		{seq: first, by: person, status: "todo"},
		{seq: 6, by: session, status: "in_progress"},
		{seq: last, by: session, status: "todo"},
	}, nil, func(*testing.T, *store.Pool) *intake.Consumers { return nil })
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	later := nativeLifecycleHint(writeChild, last)
	ids := []string{intake.DispatchEventID(1005), intake.DispatchEventID(later.Event)}
	gate := &listedProofGate{Client: r.w.dispatch, event: 1005, reached: make(chan struct{}), release: make(chan struct{}), failed: make(chan struct{})}
	r.w.dispatch = gate
	letReplayFail := sync.OnceFunc(func() { close(gate.release) })
	defer letReplayFail()

	reading := make(chan struct{})
	var started atomic.Bool
	r.queue.prepare = func(ctx context.Context, _ string) error {
		if started.Swap(true) {
			return nil
		}
		close(reading)
		<-ctx.Done()
		return ctx.Err()
	}

	js := workflowJetStream(t, workflowNATS(t))
	var completed atomic.Uint64
	firstResult, repeatResult := make(chan error, 1), make(chan error, 1)
	settleRepeat := make(chan struct{})
	letRepeatReturn := sync.OnceFunc(func() { close(settleRepeat) })
	spec := intake.ConsumerSpec{
		Project: r.w.dispatchProject, AckWait: time.Minute, NakDelay: time.Millisecond, Logger: r.w.log,
		ReadDispatchEvent: r.w.dispatch.IssueEvent, ReadDispatchProjectEvent: r.w.dispatch.ProjectEvent,
	}
	r.queue.configureIntake(&spec)
	handoff := spec.HandoffIssue
	spec.HandoffIssue = func(ctx context.Context, hint intake.IssueHint, complete func(error)) bool {
		if hint != later {
			t.Errorf("the broker offered %+v, want the later todo %+v", hint, later)
		}
		return handoff(ctx, hint, func(err error) {
			switch completed.Add(1) {
			case 1:
				firstResult <- err
			case 2:
				repeatResult <- err
				select {
				case <-settleRepeat:
				case <-ctx.Done():
				}
			}
			complete(err)
		})
	}
	consumers, err := intake.OpenConsumers(ctx, js, r.w.pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	r.w.consumers = consumers
	defer consumers.Close()
	defer letRepeatReturn()
	if err := consumers.StartDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	stored, found, err := r.w.dispatch.IssueEvent(ctx, writeChild, later.Event)
	if err != nil || !found {
		t.Fatalf("read the later Dispatch event: found %t, %v", found, err)
	}
	subject := dispatchSubject(writeChild, later.Kind)
	payload, err := json.Marshal(dispatchEnvelope(subject, later.Event, stored))
	if err != nil {
		t.Fatal(err)
	}
	published, err := js.Publish(ctx, subject, payload)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(ctx, "legion-go-"+r.w.dispatchProject+"-dispatch")
	if err != nil {
		t.Fatal(err)
	}

	testwait.Receive(t, "JetStream's first delivery starts reading", reading)
	listedTodoRig{t: t, w: r.w, queue: r.queue, seq: last}.listed()
	if err := testwait.Receive(t, "the first broker delivery returns from the canceled read", firstResult); !errors.Is(err, context.Canceled) {
		t.Fatalf("the first broker delivery returned %v, want a canceled read", err)
	}
	testwait.Receive(t, "the ordered replay starts with todo 5", gate.reached)
	letReplayFail()
	testwait.Eventually(t, "todo 5 remains reserved on the replay retry", func() bool {
		events, _ := owedListedReplay(r.queue, writeChild)
		return len(events) > 0 && events[0] == 1005
	})
	if err := testwait.Receive(t, "JetStream redelivers todo 7 to the reserved issue", repeatResult); err == nil {
		t.Fatal("the redelivered todo 7 completed while replay still owed todo 5")
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Delivered.Stream != published.Sequence || info.NumRedelivered == 0 || info.AckFloor.Stream >= published.Sequence {
		t.Fatalf("JetStream delivery %+v, redeliveries %d, ack floor %d; want stream message %d redelivered and unacknowledged",
			info.Delivered, info.NumRedelivered, info.AckFloor.Stream, published.Sequence)
	}
	got := readIssue(t, r.w.pool, writeChild)
	seen, err := intake.Applied(ctx, r.w.pool, "dispatch", ids)
	if err != nil {
		t.Fatal(err)
	}
	if got.Generation != 1 || got.LastDispatchSeq != 4 || seen[ids[0]] || seen[ids[1]] {
		t.Fatalf("redelivery overtook replay: generation %d, cursor %d, receipts %v; want generation 1 at 4 without either receipt", got.Generation, got.LastDispatchSeq, seen)
	}

	r.queue.retry(ctx)
	letRepeatReturn()
	dispatchHandled(t, js, r.w.dispatchProject, published.Sequence)
	got = readIssue(t, r.w.pool, writeChild)
	seen, err = intake.Applied(ctx, r.w.pool, "dispatch", ids)
	if err != nil {
		t.Fatal(err)
	}
	r.queue.mu.Lock()
	_, reserved := r.queue.statusReplays[writeChild]
	r.queue.mu.Unlock()
	if got.Generation != 2 || got.ReadmittedSeq != first || got.LastDispatchSeq != last || !seen[ids[0]] || !seen[ids[1]] || reserved {
		t.Fatalf("after JetStream acknowledges the later todo: generation %d, readmitted at %d, cursor %d, receipts %v, reserved %t; want generation 2 from 5 at 7 with both receipts and no reservation",
			got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, seen, reserved)
	}
}
