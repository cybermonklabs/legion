package daemon

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workerevent"
)

// A launch whose process never registers, or dies before that, fails. The daemon shows it as failed, and
// neither its state view nor what it tells Dispatch counts it as a running agent or as an agent that got work.
func TestAFailedTaskLaunchIsReportedNeitherRunningNorGivenWork(t *testing.T) {
	t.Parallel()
	t.Run("its process never registers", func(t *testing.T) {
		t.Parallel()
		failedTaskLaunch(t, supervise.CauseNeverRegistered)
	})
	t.Run("its process dies before it registers", func(t *testing.T) {
		t.Parallel()
		failedTaskLaunch(t, supervise.CauseDied)
	})
}

func failedTaskLaunch(t *testing.T, cause supervise.FailureCause) {
	t.Helper()
	const task = "build"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	clock := &heldClock{}
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.Clock, rig.sup.deps.TaskClaim = clock, st.HasTaskClaim
	rig.sup.deps.TaskProcessHeld = st.TaskProcessHeld
	rig.sup.deps.Limits.LaunchFailures = 1

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &bindingsSeenDispatch{registrationRecoveryDispatch: &registrationRecoveryDispatch{store: st, team: take.TeamRun, task: task}}
	w := &workflowRuntime{
		bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: rig.sup}, limits: rig.sup.deps.Limits,
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: task, Role: "implementer"}, Current: true}}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("start the Dispatch-confirmed task: %v", err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || launch.ProcessLocator == nil || len(rig.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("the runtime did not start the task's process: %+v, found %t, %v", launch, found, err)
	}

	if cause == supervise.CauseDied {
		rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		m, unpin, found, err := rig.sup.MachineOf(ctx, launch.Claim)
		if err != nil || !found {
			t.Fatalf("load the launch's machine: found %t, %v", found, err)
		}
		defer unpin()
		if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *launch.ProcessLocator, Kind: runtime.Gone, At: clock.Now()}}); err != nil {
			t.Fatalf("observe the death of the process: %v", err)
		}
	} else {
		rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Gone})
		timeouts := rig.sup.deps.Timeouts
		clock.advance(runtime.RegistrationDeadline(timeouts.Boot, timeouts.RegistrationIntervals, rig.rt.ProvisionBound()))
		if n := clock.fireKind(supervise.TimerRegistration); n != 1 {
			t.Fatalf("fired %d registration deadlines, want one", n)
		}
	}
	for range 2 {
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("observe the failed task launch: %v", err)
		}
	}

	failed, found, err := st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || failed.State != supervise.StateExhausted || failed.FailureCause != cause || len(rig.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("the failed launch left claim %+v (found %t, %v) after %d starts, want it exhausted for %s after one", failed, found, err,
			len(rig.rt.CallsOf("Spawn")), cause)
	}
	view := api.ClaimViewOf(failed)
	if view.State != string(api.ClaimExhausted) || view.InTurn == nil || *view.InTurn || view.Session != "" ||
		view.PendingTask != nil || view.LastTurnStart != nil || view.Failure == nil || view.Failure.Cause != cause {
		t.Fatalf("the daemon's state view of the failed launch = %+v, want it exhausted, in no turn, with no session, no pending task and its failure", view)
	}
	if failed.Pending != nil || !failed.LastTurnStart.IsZero() {
		t.Fatalf("the failed launch holds the task %+v and a turn started at %v, want neither", failed.Pending, failed.LastTurnStart)
	}

	sent := client.seen()
	if len(sent) == 0 {
		t.Fatal("Dispatch saw no confirmation of the launch, so the check of what it was told reads nothing")
	}
	for _, binding := range sent {
		if binding.Session != "" || binding.TaskText != nil {
			t.Fatalf("Dispatch was told the failed launch has the session %q and the task text %+v, want neither: %+v", binding.Session, binding.TaskText, sent)
		}
	}
	var session string
	var model *string
	if err := st.Pool().QueryRow(ctx, `select session, execution_model from task_agent_launches
		where issue = $1 and attempt = $2::uuid and launch = $3`, custodyTestIssue, custodyTestAttempt, launch.Launch).Scan(&session, &model); err != nil {
		t.Fatalf("read the failed launch's record: %v", err)
	}
	var executions int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = $1 and payload->'execution'->>'execution_model' is not null`,
		workerevent.TaskLaunchExecutionKind).Scan(&executions); err != nil {
		t.Fatalf("count the execution reports owed to Dispatch: %v", err)
	}
	if session != "" || model != nil || executions != 0 {
		t.Fatalf("the failed launch records the session %q and the model %v, and owes Dispatch %d running-model reports; want none", session, model, executions)
	}
}

type bindingsSeenDispatch struct {
	*registrationRecoveryDispatch
	mu   sync.Mutex
	sent []report.Binding
}

func (d *bindingsSeenDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, n uint64, binding report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	d.sent = append(d.sent, binding)
	d.mu.Unlock()
	return d.registrationRecoveryDispatch.ConfirmTaskLaunch(ctx, issue, attempt, n, binding)
}

func (d *bindingsSeenDispatch) seen() []report.Binding {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]report.Binding(nil), d.sent...)
}
