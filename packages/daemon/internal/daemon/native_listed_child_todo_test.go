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
		func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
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
			r := listedTodoRig{t: t, w: w, queue: queue, todo: snapshot}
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
	for _, verified := range []bool{false, true} {
		for _, queued := range []bool{false, true} {
			t.Run(fmt.Sprintf("verified=%t/queued=%t", verified, queued), func(t *testing.T) {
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
					map[string]any{"closed_at": time.Now(), "close": closeFields})
				r.read(closed)
				settle()
				admit()
				before := r.issue()
				if before.Phase != phase.Done || before.LastDispatchSeq != 2 || (before.ClosedOnChecksAt != nil) != verified {
					t.Fatalf("premise: the root has not recorded its close at revision 2: %+v", before)
				}
				first := showRoot("todo", "issue.updated", gcPerson, []string{"status", "closed_at"}, map[string]any{"closed_at": nil})
				r.board.setStatus(parent, "backlog")
				park := r.board.store(parent, "issue.updated", gcPerson, map[string]any{"key": parent, "title": parent, "rank": "A", "resolved_repo": gcRepo,
					"status": "backlog", "labels": []string{dispatch.LegionLabel}, "changed": []string{"status"}, "parent": nil, "ancestors": []string{}})
				notice := r.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": parent, "by_seq": park.Revision, "cause": "backlog"})
				progress := showRoot("in_progress", "issue.updated", gcPerson, []string{"status"}, nil)
				last := showRoot("todo", "issue.updated", gcPerson, []string{"status"}, nil)
				if first.Revision != 3 || notice.Revision != 4 || progress.Revision != 5 || last.Revision != 6 {
					t.Fatalf("premise: root events occupy revisions %d, %d, %d and %d, want 3, 4, 5 and 6",
						first.Revision, notice.Revision, progress.Revision, last.Revision)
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

func TestAPersonCanParkARootThatAListingReadmittedAcrossAHistoryGap(t *testing.T) {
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
