package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestTaskLaunchDoesNotSpawnAfterItsIssueStopsDuringConfirmation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq, stopped_by)
		values ('LEGION-210', 'LEGION', 'LEGION-210', 'Other work', 'implementing', 1, 'in_progress', 'B', 2, 'LEGION-210')`); err != nil {
		t.Fatal(err)
	}
	client := &taskStopConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}, store: st}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}, Current: true}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil && !errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatal(err)
	}
	if client.confirmations != 2 {
		t.Fatalf("Dispatch confirmed %d times, want the stop to land during the final confirmation", client.confirmations)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("runtime spawned %d processes after this issue's stop committed", len(calls))
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if client.confirmations != 2 {
		t.Fatalf("the stopped issue confirmed a new launch: %d confirmations", client.confirmations)
	}
	if _, err := st.Pool().Exec(ctx, `update issues set stopped_by = '' where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("runtime spawned %d processes after this issue resumed while its sibling stayed stopped, want one", len(calls))
	}
}

type taskStopConfirmation struct {
	taskConfirmationTestClient
	store *store.Store
}

func (c *taskStopConfirmation) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil && c.confirmations == 2 {
		_, err = c.store.Pool().Exec(ctx, `update issues set stopped_by = 'LEGION-208' where key = $1`, issue)
	}
	return confirmed, err
}
