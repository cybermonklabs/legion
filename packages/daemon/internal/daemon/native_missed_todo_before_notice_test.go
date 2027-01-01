package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// TestANativeNoticeAfterAMissedTodoHoldsTheChildTheTodoResumed: a person parks the child at its 2,
// moves it back to todo at its 3 (its own authorized move, which resumes it), and OTHER-1's stop
// writes its notice on it at its 4, a newer stop. In every order the worker reads them, the child
// ends held with OTHER-1's receipt, never runs while it is taken, and its own todo at 5 resumes it:
//   - the notice delivered while the todo was missed, then the todo delivered late;
//   - a reload after both were missed, then both delivered late;
//   - the control: the todo delivered, then the notice.
func TestANativeNoticeAfterAMissedTodoHoldsTheChildTheTodoResumed(t *testing.T) {
	t.Parallel()
	const source, bySeq = "OTHER-1", 14
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	notice := issueEvent(nativeParkChild, 4, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"})
	noticeRead := intake.IssueHint{Issue: nativeParkChild, Kind: intake.StopReachedEventType, Event: 1004, Revision: 4}
	todoRead := nativeLifecycleHint(nativeParkChild, 3)
	reload := intake.IssueHint{Issue: nativeParkChild, Reload: true}
	for _, tc := range []struct {
		name      string
		reads     []intake.IssueHint
		heldFrom  int
		readNames []string
	}{
		{name: "the notice delivered, then the todo before it delivered late", reads: []intake.IssueHint{noticeRead, todoRead},
			readNames: []string{"the notice at 4", "the late todo at 3"}},
		{name: "a reload after both were missed, then both delivered late", reads: []intake.IssueHint{reload, todoRead, noticeRead},
			readNames: []string{"a reload", "the late todo at 3", "the late notice at 4"}},
		{name: "control: the todo delivered, then the notice", reads: []intake.IssueHint{todoRead, noticeRead}, heldFrom: 1,
			readNames: []string{"the todo at 3", "the notice at 4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			seedNativeParkTree(t, pool, records)
			board := nativeParkBoard(map[int64]json.RawMessage{
				1002: nativeParkMove(2, person, "backlog", ""), 1003: nativeParkMove(3, person, "todo", ""), 1004: notice})
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			if _, err := queue.applyLifecycle(ctx, nativeParkSnapshot("backlog", 2), nativeLifecycleHint(nativeParkChild, 2), queue.work.dispatch.IssueEvent); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, pool, nativeParkChild).StoppedBy; got != nativeParkChild {
				t.Fatalf("premise: the person's backlog left %s stopped by %q, want itself", nativeParkChild, got)
			}
			snapshot := nativeParkSnapshot("todo", 4)
			queue.client = missedTodoSnapshots{snapshot: &snapshot}
			receipt := func() int64 {
				t.Helper()
				seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+nativeParkChild, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return records.StopsSeen(ctx, tx, nativeParkChild)
				})
				if err != nil {
					t.Fatal(err)
				}
				return seen[source].BySeq
			}
			for i, read := range tc.reads {
				if err := queue.reconcile(ctx, read); err != nil {
					t.Fatalf("the worker's read of %s: %v", tc.readNames[i], err)
				}
				got := readIssue(t, pool, nativeParkChild)
				if got.StoppedBy == "" && receipt() != 0 {
					t.Fatalf("%s after %s is held by nothing at %s/%s while %s's receipt at %d is taken; want it held",
						nativeParkChild, tc.readNames[i], got.Phase, got.Status, source, receipt())
				}
				if i >= tc.heldFrom && (got.StoppedBy == "" || receipt() != bySeq) {
					t.Fatalf("%s after %s stands at %s/%s, stopped by %q, receipt %d; want it held, with %s's receipt %d",
						nativeParkChild, tc.readNames[i], got.Phase, got.Status, got.StoppedBy, receipt(), source, bySeq)
				}
			}
			board.events[1005] = nativeParkMove(5, person, "todo", "")
			newer := nativeParkSnapshot("todo", 5)
			queue.client = missedTodoSnapshots{snapshot: &newer}
			if err := queue.reconcile(ctx, nativeLifecycleHint(nativeParkChild, 5)); err != nil {
				t.Fatalf("the worker's read of the child's own todo at 5: %v", err)
			}
			if got := readIssue(t, pool, nativeParkChild); got.StoppedBy != "" {
				t.Fatalf("%s after its own todo at 5, newer than %s's stop at its 4, stands at %s/%s, stopped by %q, receipt %d; want nothing holding it",
					nativeParkChild, source, got.Phase, got.Status, got.StoppedBy, receipt())
			}
		})
	}
}

// missedTodoSnapshots answers the worker's snapshot reads with the snapshot the test sets. It is the walk
// branch's nativeRecoverySnapshots, named for this file so the file builds on the intake branch alone.
type missedTodoSnapshots struct {
	dispatch.TaskIssueClient
	snapshot *dispatch.WorkflowSnapshot
}

func (c missedTodoSnapshots) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return *c.snapshot, nil
}
