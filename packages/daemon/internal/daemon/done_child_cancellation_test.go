package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// doneChildCancelEvent is the managing parent's reasoned cancellation of the child at seq. It names
// its close request, so the decoder reads a CancelledCloseSeq and Dispatch's close receipt no fold.
func doneChildCancelEvent(seq int64) json.RawMessage {
	return json.RawMessage(strings.NewReplacer(`"id":3,`, fmt.Sprintf(`"id":%d,`, seq), `"seq":3,`, fmt.Sprintf(`"seq":%d,`, seq)).
		Replace(string(missedReasonedCancelEvent())))
}

// doneCancelDispatch counts the child's close receipt reads (dispatch.HTTPClient.FoldCloseSequence).
type doneCancelDispatch struct {
	*eventLogDispatch
	receipts int
}

func (d *doneCancelDispatch) FoldCloseSequence(ctx context.Context, key string) (int64, int64, error) {
	if key == writeChild {
		d.receipts++
	}
	return d.eventLogDispatch.FoldCloseSequence(ctx, key)
}

// doneCancelCase is a child the record holds at phase done while the daemon was down. Dispatch
// lists it done at listed, with cancelled_close_seq at cancelled (every cancelled close, folds
// too), and its close receipt reads the fold at fold (0 for no fold).
type doneCancelCase struct {
	name                       string
	status                     string
	events                     []json.RawMessage
	listed, closeSeq           int64
	fold, cancelled            int64
	pending, parentWaits, kept bool
}

func doneCancelCases() []doneCancelCase {
	reopened := []json.RawMessage{writeEvent(2, "person", "in_progress"), doneChildCancelEvent(3), editEvent(4, "person", record.DoneStatus)}
	return []doneCancelCase{
		{name: "(a) a done child reopened and cancelled", status: record.DoneStatus, events: reopened, listed: 4, closeSeq: 3, cancelled: 3},
		{name: "(b) a child whose verified close waits in the outbox", status: "retro", events: []json.RawMessage{doneChildCancelEvent(2)},
			listed: 2, closeSeq: 2, cancelled: 2, pending: true},
		{name: "(c) a done child reopened and cancelled under its waiting parent", status: record.DoneStatus, events: reopened,
			listed: 4, closeSeq: 3, cancelled: 3, parentWaits: true},
		{name: "control: a done child folded", status: record.DoneStatus,
			events: []json.RawMessage{writeEvent(2, "person", "in_progress"), committedFoldEvent(), editEvent(4, "person", record.DoneStatus)},
			listed: 4, closeSeq: 3, fold: 3, cancelled: 3},
		{name: "control: a done child relisted with a later edit", status: record.DoneStatus,
			events: []json.RawMessage{editEvent(2, "person", record.DoneStatus)}, listed: 2, kept: true},
	}
}

func doneCancelBoard(t *testing.T, tc doneCancelCase) (*workflowRuntime, *doneCancelDispatch, *syncBuffer) {
	t.Helper()
	w, client, logs := writeBoard(t, record.DoneStatus, tc.listed, tc.events, nil)
	child := closedWriteChild()
	child.Status = tc.status
	if tc.status == record.DoneStatus {
		child.DispatchStatus = record.DoneStatus
	}
	putOutboxIssue(t, w.pool, w.records, child)
	for i, summary := range client.listed {
		if summary.Key == writeChild {
			summary.CancelledCloseSeq = tc.cancelled
			client.listed[i] = summary
		}
	}
	client.issues = make(map[string]dispatch.Issue, len(client.listed))
	for _, summary := range client.listed {
		client.issues[summary.Key] = summary.Issue()
	}
	client.foldCloseSeq = map[string]int64{writeChild: tc.fold}
	if tc.pending {
		if err := store.Transact(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := record.NewStore().OpenFlowRun(ctx, tx, child, time.Now().UTC().Add(-time.Hour), "admission", false); err != nil {
				return err
			}
			return w.engine.CloseDelivered(ctx, tx, writeChild, tc.status)
		}); err != nil {
			t.Fatalf("queue the child's verified close and open its run: %v", err)
		}
	}
	if tc.parentWaits {
		waitOnAnOpenChild(t, w.pool, *readIssue(t, w.pool, writeRoot), writeChild)
	}
	d := &doneCancelDispatch{eventLogDispatch: client}
	w.dispatch = d
	return w, d, logs
}

type doneCancelState struct {
	seq                                     int64
	phase                                   phase.Phase
	status                                  string
	rows, closeRows, suspensions, ownCloses int
	openRuns, deliveredRuns                 int
	wakes, foldErrors, receipts, events     int
	parentWaits                             bool
}

func readDoneCancelState(t *testing.T, w *workflowRuntime, d *doneCancelDispatch, logs *syncBuffer) doneCancelState {
	t.Helper()
	var s doneCancelState
	// The cancellation's own writes are the fold's suspension and the issue_close of each claim on
	// the child (workflow.leaveCancelledChild); every other row of the child is residue.
	if err := w.pool.QueryRow(t.Context(), `select
		(select count(*) from outbox where issue = $1),
		(select count(*) from outbox where issue = $1 and kind = $2),
		(select count(*) from outbox where issue = $1 and kind = $3),
		(select count(*) from outbox where issue = $1 and kind = $4 and payload->>'op' = 'issue_close'
			and payload->>'reason' = $1 || ' was cancelled by its managing parent'),
		(select count(*) from flow_runs where issue = $1 and ended_at is null),
		(select count(*) from flow_runs where issue = $1 and delivered_at is not null)`,
		writeChild, string(record.OutboxKindDispatchStatus), string(record.OutboxKindIssueSuspend), string(record.OutboxKindSupervise)).
		Scan(&s.rows, &s.closeRows, &s.suspensions, &s.ownCloses, &s.openRuns, &s.deliveredRuns); err != nil {
		t.Fatal(err)
	}
	child := readIssue(t, w.pool, writeChild)
	s.seq, s.phase, s.status = child.LastDispatchSeq, child.Phase, child.Status
	s.parentWaits = readIssue(t, w.pool, writeRoot).WaitsOnChildren()
	text := logs.String()
	s.wakes = strings.Count(text, "a cancelled child ends its parent")
	s.foldErrors = strings.Count(text, "could not reconcile a committed child fold")
	s.receipts, s.events = d.receipts, d.logReads[writeChild]
	return s
}

func doneCancelBootList(t *testing.T, w *workflowRuntime) {
	t.Helper()
	if w.taskIssues == nil {
		w.taskIssues = &taskIssueQueue{work: w}
	}
	if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
		t.Fatalf("boot listing: %v", err)
	}
}

// doneCancelReconcile runs the task queue: the roster's reload of the child, or the notification of
// its close where the stream still holds it, for a child its parent's plan binds or does not bind.
// The snapshot client implements WorkflowSnapshot alone: any task custody call (a release, a take)
// on these routes panics, so the outside attempt and other teams' slots stay untouched.
func doneCancelReconcile(t *testing.T, w *workflowRuntime, tc doneCancelCase, parent *dispatch.WorkflowTaskReference, notified bool) {
	t.Helper()
	snapshot := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Revision: tc.listed, Status: record.DoneStatus, Parent: parent}
	queue, err := newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: snapshot},
		func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues = queue
	hint := intake.IssueHint{Issue: writeChild, Revision: tc.listed, Reload: true}
	if notified {
		hint = intake.IssueHint{Issue: writeChild, Revision: tc.closeSeq, Event: tc.closeSeq, Kind: "issue.closed"}
	}
	if err := queue.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("reconcile %+v: %v", hint, err)
	}
}

func requireDoneCancelOutcome(t *testing.T, tc doneCancelCase, before, after doneCancelState) {
	t.Helper()
	if after.foldErrors != 0 {
		t.Fatalf("the listing could not apply the close of the child (%d warnings)", after.foldErrors)
	}
	if tc.kept {
		if after.rows != before.rows || after.seq != before.seq || after.phase != before.phase || after.wakes != 0 || after.events != 0 {
			t.Fatalf("a plain relist changed the settled child: %+v -> %+v", before, after)
		}
		return
	}
	if after.seq != tc.listed || after.phase != phase.Done || after.status != record.DoneStatus {
		t.Fatalf("the close at %d left the child at sequence %d, phase %s, status %s; want sequence %d at phase done, status done",
			tc.closeSeq, after.seq, after.phase, after.status, tc.listed)
	}
	if after.closeRows != 0 {
		t.Fatalf("%d close requests or status writes of the cancelled child are still queued", after.closeRows)
	}
	if after.openRuns != 0 || after.deliveredRuns != 0 {
		t.Fatalf("the cancelled child has %d open runs and %d delivered runs, want none", after.openRuns, after.deliveredRuns)
	}
	if residue := after.rows - after.suspensions - after.ownCloses; (tc.fold != 0) != (after.suspensions != 0) || residue != 0 {
		t.Fatalf("the child's outbox holds %d rows: %d suspensions, %d issue_close of its claims and %d others; a fold queues its own suspension, a reasoned cancellation none (fold %d)",
			after.rows, after.suspensions, after.ownCloses, residue, tc.fold)
	}
	wakes := 0
	if tc.parentWaits {
		wakes = 1
	}
	if after.wakes != wakes || after.parentWaits {
		t.Fatalf("the cancellation woke the parent %d times, want %d; the parent still waits: %t", after.wakes, wakes, after.parentWaits)
	}
}

func TestADoneChildsMissedReasonedCancellationLeavesNoResidue(t *testing.T) {
	t.Parallel()
	bound := &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "child-task"}
	routes := []struct {
		name     string
		notified bool
		run      func(*testing.T, *workflowRuntime, doneCancelCase)
	}{
		{name: "the boot listing", run: func(t *testing.T, w *workflowRuntime, _ doneCancelCase) { doneCancelBootList(t, w) }},
		{name: "the roster's reload", run: func(t *testing.T, w *workflowRuntime, tc doneCancelCase) { doneCancelReconcile(t, w, tc, nil, false) }},
		{name: "the notification of an unbound child", notified: true,
			run: func(t *testing.T, w *workflowRuntime, tc doneCancelCase) { doneCancelReconcile(t, w, tc, nil, true) }},
		{name: "the notification of a bound child", notified: true,
			run: func(t *testing.T, w *workflowRuntime, tc doneCancelCase) { doneCancelReconcile(t, w, tc, bound, true) }},
	}
	for _, tc := range doneCancelCases() {
		for _, route := range routes {
			if route.notified && tc.closeSeq == 0 {
				continue
			}
			t.Run(tc.name+" through "+route.name, func(t *testing.T) {
				w, d, logs := doneCancelBoard(t, tc)
				before := readDoneCancelState(t, w, d, logs)
				route.run(t, w, tc)
				after := readDoneCancelState(t, w, d, logs)
				requireDoneCancelOutcome(t, tc, before, after)
				for range 2 {
					doneCancelBootList(t, w)
				}
				again := readDoneCancelState(t, w, d, logs)
				if tc.kept {
					// The settled child's receipt read stays as it is today; it reads no log.
					again.receipts = after.receipts
				}
				if again != after {
					t.Fatalf("two more boot listings changed the child or read Dispatch again: %+v -> %+v", after, again)
				}
			})
		}
	}
}
