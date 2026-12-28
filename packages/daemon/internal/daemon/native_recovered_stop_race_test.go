package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// racingRecoveryBoard is a nativeRecoveryBoard whose events page runs a step before it answers, as
// another worker's write that commits while the issue worker reads the issue's log.
type racingRecoveryBoard struct {
	*nativeRecoveryBoard
	during func()
}

func (b *racingRecoveryBoard) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	if during := b.during; during != nil {
		b.during = nil
		during()
	}
	return b.nativeRecoveryBoard.EventsPage(ctx, issue, after)
}

// TestANativeRecoveredOwnStopLeavesARunReadmittedWhileTheWorkerReadItsLog: the issue worker reads a
// running root at the controller's backlog at 2 that it missed, and while it reads the root's log, a
// readmission of the root at its authorized move at 5 commits (the native listing does not run on
// the root's issue-queue key). The recovered stop at 2 is older than the run that began at 5: under
// the admission lock the custody write sees that run and takes nothing, so the root keeps its new
// run, with no hold, no receipt and no new end row. The control: the controller's backlog at 6,
// after that readmission, stops the root.
func TestANativeRecoveredOwnStopLeavesARunReadmittedWhileTheWorkerReadItsLog(t *testing.T) {
	t.Parallel()
	const root = "LEGION-390"
	ctx := t.Context()
	person, controller := dispatch.Actor{Kind: "user", ID: "smoke"}, dispatch.Actor{Kind: "session", ID: "ses-controller"}
	labelled := []string{dispatch.LegionLabel}
	event := func(seq int64, actor dispatch.Actor, status string, changed string, fields map[string]any) json.RawMessage {
		payload := map[string]any{"key": root, "title": root, "status": status, "rank": "U", "labels": labelled,
			"resolved_repo": "acme/widgets", "changed": []string{changed}}
		for name, value := range fields {
			payload[name] = value
		}
		return issueEvent(root, seq, "issue.updated", actor, payload)
	}
	parked := map[string]any{"status_role": string(claim.RoleController)}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	running := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true}
	putOutboxIssue(t, pool, records, running)
	ends := func() (rows int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'end_session'`, root).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	receipt := func() int64 {
		t.Helper()
		seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+root, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
			return records.StopsSeen(ctx, tx, root)
		})
		if err != nil {
			t.Fatal(err)
		}
		return seen[root].BySeq
	}
	backlog := event(2, controller, "backlog", "status", parked)
	log := []json.RawMessage{event(1, person, "in_progress", "title", nil), backlog, event(3, person, "backlog", "title", nil)}
	snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 3}
	inner := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1002: backlog}},
		log: map[string][]json.RawMessage{root: log}, snapshot: &snapshot}
	readmitted := running
	readmitted.Generation, readmitted.ReadmittedGeneration, readmitted.ReadmittedSeq, readmitted.LastDispatchSeq = 2, 2, 5, 5
	board := &racingRecoveryBoard{nativeRecoveryBoard: inner, during: func() {
		putOutboxIssue(t, pool, records, readmitted)
	}}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	engine.UseTaskSynchronize()
	queue := nativeStopQueue(t, pool, records, board, engine)
	queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
	before := ends()

	if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1003, Revision: 3}); err != nil {
		t.Fatalf("the worker's read of the title edit at 3: %v", err)
	}
	if board.during != nil {
		t.Fatal("premise: the worker never read the root's log, so no readmission raced it")
	}
	if got := readIssue(t, pool, root); got.StoppedBy != "" || !record.InWorkflow(*got) || got.Generation != 2 || receipt() != 0 || ends() != before {
		t.Fatalf("%s, readmitted at 5 while the worker read the backlog at 2 it missed, stands at %s/%s, generation %d, stopped by %q, receipt %d, end rows %d (were %d); want its run at 5 kept: no hold, no receipt, no end row",
			root, got.Phase, got.Status, got.Generation, got.StoppedBy, receipt(), ends(), before)
	}

	again := event(6, controller, "backlog", "status", parked)
	inner.events[1006] = again
	inner.log[root] = append(log, event(4, person, "todo", "status", nil), event(5, person, "in_progress", "status", nil), again)
	snapshot.Revision = 6
	if err := queue.reconcile(ctx, nativeLifecycleHint(root, 6)); err != nil {
		t.Fatalf("control: the worker's read of the controller's backlog at 6: %v", err)
	}
	if got := readIssue(t, pool, root); got.StoppedBy != root || receipt() != 6 {
		t.Fatalf("control: %s after the controller's backlog at 6, after its run began at 5, is stopped by %q with receipt %d; want itself at 6",
			root, got.StoppedBy, receipt())
	}
}
