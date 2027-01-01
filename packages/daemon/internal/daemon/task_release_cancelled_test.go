package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

// When the architect's plan replaces the default plan, Dispatch cancels the default planner's slot
// and keeps its attempt. Dispatch refuses to close a cancelled slot, so each reconcile that released
// it sent one more refused close: about four a second in the step-models chain.
func TestReleasingACancelledTaskSendsDispatchNoClose(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &closeCountingClient{}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion"}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt}
	if err := w.releaseSelectedTask(ctx, snapshot, slot); err != nil || client.closes != 1 {
		t.Fatalf("the release of a held task sent %d closes, %v; want 1", client.closes, err)
	}
	slot.Cancelled, client.cancelled = true, true
	for range 3 {
		if err := w.releaseSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatal(err)
		}
	}
	if extra := client.closes - 1; extra != 0 {
		t.Fatalf("3 releases of a cancelled task sent %d closes, which Dispatch refuses; want 0", extra)
	}
}

type closeCountingClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	closes    int
	cancelled bool
}

func (c *closeCountingClient) CloseTaskRelease(_ context.Context, _, task string, _ dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	c.closes++
	if c.cancelled {
		return dispatch.TaskRelease{}, &dispatch.Error{Status: http.StatusNotFound}
	}
	closed := time.Now()
	return dispatch.TaskRelease{Task: task, ClosedAt: &closed}, nil
}
