package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
		_, err := records.MarkStopped(ctx, tx, []string{writeChild}, writeRoot)
		return err
	})
	w.engine.UseTaskSynchronize()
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
	if _, err := r.queue.applyLifecycle(r.t.Context(), r.todo, nativeLifecycleHint(writeChild, 2)); err != nil {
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
