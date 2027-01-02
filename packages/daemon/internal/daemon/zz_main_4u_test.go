package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnImportedStartWhoseWorkerTheBootExhaustedTellsTheArchitect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const role claim.Role = "prober"
	queued := mustClaimToken(t, custodyTestIssue, role)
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
	recordImportedQueuedStart(t, st, queued, role, take.TeamRun)
	r.sup.deps.Specs = specs{}
	refusal := fmt.Sprintf("build the launch of %s: the role prompt of %s: the plan of %s does not define the role %s", queued, queued, custodyTestIssue, role)
	at := time.Now().UTC()
	exhausted := supervise.Claim{Token: queued, Project: "legion", Issue: custodyTestIssue, Tree: custodyTestIssue, Role: role,
		State: supervise.StateExhausted, Generation: 2, Session: "ses_prober_3", Failure: "launch failures ran out",
		FailureCause: supervise.CauseLaunchRefused, FailedAt: at, LastStartFailure: refusal, LastStartFailureAt: at,
		Budgets: supervise.Budgets{LaunchFailures: 1}}
	if _, err := st.PutClaim(ctx, exhausted); err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{bootStore: st, pool: st.Pool(), records: record.NewStore(), dispatch: &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
		dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: "build", Role: string(role), Type: "testing"}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	launchErr := w.launchSelectedTask(ctx, snapshot, slot)
	told := textRows(t, st.Pool(), `select payload::text from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, custodyTestIssue)
	if len(told) != 1 || !strings.Contains(told[0], custodyTestAttempt) || !strings.Contains(told[0], "does not define the role prober") {
		t.Fatalf("the start of the exhausted imported worker queued %d notices for the architect, %.600q, launch error %v; want one naming the attempt and the undefined role",
			len(told), told, launchErr)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the start of the exhausted imported worker started %d processes, want none", spawns)
	}
	if after, found, err := st.ReadClaim(ctx, queued); err != nil || !found || after.State != supervise.StateExhausted {
		t.Fatalf("after the start the worker is %s, found %t, %v; want it exhausted", after.State, found, err)
	}
	secondErr := w.launchSelectedTask(ctx, snapshot, slot)
	if again := textRows(t, st.Pool(), `select payload::text from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, custodyTestIssue); len(again) != 1 {
		t.Fatalf("a second pass (error %v) left %d notices for the architect, want the one", secondErr, len(again))
	}
}
