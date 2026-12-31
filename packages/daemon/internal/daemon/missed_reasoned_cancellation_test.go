package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// missedReasonedCancelEvent is the managing parent's reasoned cancellation of the running child at
// sequence 3: disposition cancelled with a close request and a reason, so the decoder reads a
// CancelledCloseSeq and no fold.
func missedReasonedCancelEvent() json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":3,"issue_key":%q,"seq":3,"type":"issue.closed","notify":true,`+
		`"actor":{"kind":"session","id":"managing-parent-architect","proven":true},`+
		`"payload":{"key":%q,"status":"done","title":%q,"parent":%q,"rank":"B","resolved_repo":"acme/widgets",`+
		`"close":{"disposition":"cancelled","reason":"The unfinished child will not deliver its work.",`+
		`"actor":{"kind":"session","id":"managing-parent-architect","proven":true},`+
		`"request_id":"5b0e0a52-5d8f-4b55-9a59-3d4f0c3f2f61"}}}`,
		writeChild, writeChild, writeChild, writeRoot))
}

// missedCancellationBoard records the child running (phase planning, status in_progress, at
// sequence 1) while Dispatch holds the reasoned cancellation at 3 and a later title edit at 4. No
// stream message reaches the daemon: the daemon was down at the cancellation and the message is
// gone or acked.
func missedCancellationBoard(t *testing.T, closed json.RawMessage) (*workflowRuntime, *eventLogDispatch) {
	t.Helper()
	events := []json.RawMessage{commentEvent(2), closed, editEvent(4, "person", record.DoneStatus)}
	w, client, _ := writeBoard(t, record.DoneStatus, 4, events, nil)
	for i, summary := range client.listed {
		if summary.Key == writeChild {
			// Dispatch's listing names the cancelled close (issue_queries.go cancelledCloseSequence).
			summary.CancelledCloseSeq = 3
			client.listed[i] = summary
		}
	}
	client.issues = make(map[string]dispatch.Issue, len(client.listed))
	for _, summary := range client.listed {
		client.issues[summary.Key] = summary.Issue()
	}
	child := readIssue(t, w.pool, writeChild)
	if child == nil || child.Status != "in_progress" || child.Phase != phase.Planning || child.LastDispatchSeq != 1 {
		t.Fatalf("precondition: want the child running at sequence 1 before the missed cancellation, got %+v", child)
	}
	return w, client
}

// requireCancelledRunningChild is what workflow.leaveCancelledChild leaves (R41: the cancelled
// child's local work stops): the child at phase done with status done, no open change, and no
// running task.
func requireCancelledRunningChild(t *testing.T, w *workflowRuntime, route string) {
	t.Helper()
	child := readIssue(t, w.pool, writeChild)
	if child == nil || child.Status != record.DoneStatus || child.Phase != phase.Done || child.LastDispatchSeq < 3 || child.NextChange != 0 {
		t.Fatalf("%s left the child that Dispatch cancelled with a reason at sequence 3 as %+v; want it ended at phase done with status done", route, child)
	}
	if err := store.Transact(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		plan, err := w.records.Plan(ctx, tx, child.Key, child.Generation)
		if err != nil || plan == nil {
			return err
		}
		for _, task := range plan.Tasks {
			if task.State == record.TaskRunning {
				return fmt.Errorf("%s left the cancelled child's task %s running", route, task.Task)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// missedCancellationEffects reads what the close left: the child's own outbox rows, its queued
// suspensions (a fold's alone) and the processing marks of the listing's reasoned cancellation.
func missedCancellationEffects(t *testing.T, w *workflowRuntime) (rows, suspensions, marks int, child record.Issue) {
	t.Helper()
	if err := w.pool.QueryRow(t.Context(), `select
		(select count(*) from outbox where issue = $1),
		(select count(*) from outbox where issue = $1 and kind = $2),
		(select count(*) from processed_events where source = 'dispatch' and event_id like 'cancelled-close:' || $1 || ':%')`,
		writeChild, string(record.OutboxKindIssueSuspend)).Scan(&rows, &suspensions, &marks); err != nil {
		t.Fatal(err)
	}
	if read := readIssue(t, w.pool, writeChild); read != nil {
		child = *read
	}
	return rows, suspensions, marks, child
}

func TestNativeBootAppliesAReasonedCancellationMissedWhileTheDaemonWasDown(t *testing.T) {
	t.Parallel()
	w, _ := missedCancellationBoard(t, missedReasonedCancelEvent())
	w.taskIssues = &taskIssueQueue{work: w}
	if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
		t.Fatalf("native boot listing after the missed cancellation: %v", err)
	}
	requireCancelledRunningChild(t, w, "the native boot listing")
	rows, suspensions, marks, child := missedCancellationEffects(t, w)
	if suspensions != 0 || marks != 1 {
		t.Fatalf("the reasoned cancellation queued %d suspensions and %d processing marks, want no fold's suspension and one mark", suspensions, marks)
	}
	if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
		t.Fatalf("second native boot listing: %v", err)
	}
	againRows, _, againMarks, again := missedCancellationEffects(t, w)
	if againRows != rows || againMarks != marks || again.LastDispatchSeq != child.LastDispatchSeq || again.Phase != child.Phase {
		t.Fatalf("a second boot listing applied the cancellation again: outbox rows %d -> %d, marks %d -> %d, child %+v -> %+v",
			rows, againRows, marks, againMarks, child, again)
	}
}

// The boot reads its listing first and takes the refill at the end. Between the two, the pass reads
// the closed child again (applyCommittedTaskFold) and writes the newer reading into the copy. The
// refill must keep that row: the listing's reading of the child is older.
func TestTheBootsRefillKeepsTheNewerRowOfAChildThePassReadAgain(t *testing.T) {
	t.Parallel()
	w, client := missedCancellationBoard(t, missedReasonedCancelEvent())
	for i, summary := range client.listed {
		if summary.Key == writeChild {
			// The listing shows the child done at 2, before the reasoned cancellation at 3 and the
			// edit at 4 that the read of the child (client.issues) shows.
			summary.LastSeq, summary.CancelledCloseSeq = 2, 0
			client.listed[i] = summary
		}
	}
	w.taskIssues = &taskIssueQueue{work: w}
	w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
	if _, err := w.pool.Exec(t.Context(), `insert into dispatch_issue_refills (project) values ('CAPTURE') on conflict (project) do update set refilled_at = null`); err != nil {
		t.Fatalf("mark CAPTURE for the refill: %v", err)
	}

	if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
		t.Fatalf("the marked boot: %v", err)
	}

	var stamped bool
	if err := w.pool.QueryRow(t.Context(), `select refilled_at is not null from dispatch_issue_refills where project = 'CAPTURE'`).Scan(&stamped); err != nil || !stamped {
		t.Fatalf("CAPTURE's refill mark stamped = %v, %v; want the boot to take the refill", stamped, err)
	}
	var root int64
	if err := w.pool.QueryRow(t.Context(), `select dispatch_seq from dispatch_issues where key = $1`, writeRoot).Scan(&root); err != nil || root != 1 {
		t.Fatalf("the copy's row of %s = %d, %v; want the refill to write it at the listed 1", writeRoot, root, err)
	}
	var status string
	var seq, statusSeq, cancelled, applied int64
	if err := w.pool.QueryRow(t.Context(), `select status, dispatch_seq, status_seq, cancelled_close_seq, applied_seq from dispatch_issues where key = $1`,
		writeChild).Scan(&status, &seq, &statusSeq, &cancelled, &applied); err != nil {
		t.Fatalf("read the copy's row of %s: %v", writeChild, err)
	}
	if status != record.DoneStatus || seq != 4 || statusSeq != 4 || cancelled != 3 || applied != 4 {
		t.Fatalf("the copy holds %s %s at %d (status at %d), cancelled at %d, applied at %d; want done at 4, cancelled at 3 and applied at 4: "+
			"the listing's reading at 2 is older than the read of the boot that wrote the row", writeChild, status, seq, statusSeq, cancelled, applied)
	}
}

type missedCancellationSnapshots struct {
	dispatch.TaskIssueClient
	snapshot dispatch.WorkflowSnapshot
}

func (c missedCancellationSnapshots) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return c.snapshot, nil
}

func TestNativeTaskQueueAppliesAReasonedCancellationOfAChild(t *testing.T) {
	t.Parallel()
	bound := &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "child-task"}
	redelivered := intake.IssueHint{Issue: writeChild, Revision: 3, Event: 3, Kind: "issue.closed"}
	for _, tc := range []struct {
		name   string
		closed json.RawMessage
		fold   bool
		parent *dispatch.WorkflowTaskReference
		hint   intake.IssueHint
	}{
		// Control: the durable consumer redelivers the notification of a child its parent's plan
		// does not bind (snapshot.Parent nil), and applyTaskCloseObservation applies it.
		{name: "the redelivered notification of an unbound child", closed: missedReasonedCancelEvent(), hint: redelivered},
		// Control: a fold (close request null) read on the reload stays a fold.
		{name: "the roster's reload of a folded child", closed: committedFoldEvent(), fold: true,
			hint: intake.IssueHint{Issue: writeChild, Revision: 4, Reload: true}},
		// The notification is gone (stream age 72 h, or a recreated consumer): the roster reads the
		// slotted child again with a reload hint.
		{name: "the roster's reload of an unbound child after the notification is gone", closed: missedReasonedCancelEvent(),
			hint: intake.IssueHint{Issue: writeChild, Revision: 4, Reload: true}},
		// The notification of a child bound to its parent's task: the queue settles and acks it.
		{name: "the notification of a child bound to its parent's task", closed: missedReasonedCancelEvent(), parent: bound, hint: redelivered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := missedCancellationBoard(t, tc.closed)
			snapshot := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Revision: 4, Open: false,
				Status: record.DoneStatus, Parent: tc.parent}
			queue, err := newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: snapshot},
				func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			queue.lifecycleHandlers = admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
			w.taskIssues = queue
			if err := queue.reconcile(t.Context(), tc.hint); err != nil {
				t.Fatalf("reconcile %+v: %v", tc.hint, err)
			}
			requireCancelledRunningChild(t, w, "the native task queue's "+tc.name)
			rows, suspensions, _, child := missedCancellationEffects(t, w)
			if tc.fold != (suspensions != 0) {
				t.Fatalf("%s queued %d suspensions; a fold queues its own and a reasoned cancellation none (fold %t)", tc.name, suspensions, tc.fold)
			}
			// Every other route after the first: the boot listing and the redelivered notification.
			if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
				t.Fatalf("boot listing after %s: %v", tc.name, err)
			}
			if err := queue.reconcile(t.Context(), redelivered); err != nil {
				t.Fatalf("redelivered notification after %s: %v", tc.name, err)
			}
			againRows, againSuspensions, _, again := missedCancellationEffects(t, w)
			if againRows != rows || againSuspensions != suspensions || again.LastDispatchSeq != child.LastDispatchSeq || again.Phase != child.Phase {
				t.Fatalf("a second route applied %s again: outbox rows %d -> %d, suspensions %d -> %d, child %+v -> %+v",
					tc.name, rows, againRows, suspensions, againSuspensions, child, again)
			}
		})
	}
}
