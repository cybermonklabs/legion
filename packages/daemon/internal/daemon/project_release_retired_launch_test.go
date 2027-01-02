package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAProjectReleaseOpensTheTaskOfALaunchItRetiredAndDeletesThePod(t *testing.T) {
	t.Parallel()
	r, launch := newUnstartedLaunchRig(t)
	if err := r.w.bootStore.RecordTaskSession(r.ctx, launch, "ses-resumed"); err != nil {
		t.Fatal(err)
	}
	releaseTheRetiredLaunch(r, launch)
}

func TestAProjectReleaseRetiresTheLaunchAnOlderDaemonEndedWithNoObservedTime(t *testing.T) {
	t.Parallel()
	r, launch := newUnstartedLaunchRig(t)
	tag, err := r.w.pool.Exec(r.ctx, `update task_agent_launches set ended_at = statement_timestamp(), process_generation = 0, prepared_pod = null
		where binding_id = $1::uuid and session = '' and ended_at is null and execution_ended_at is null and scope_end is null`, launch.BindingID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("end the launch as an older daemon did at a checkout mismatch: %d rows, %v", tag.RowsAffected(), err)
	}
	releaseTheRetiredLaunch(r, launch)
	var queued int
	if err := r.w.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = $1 and payload->'execution'->>'binding_id' = $2`,
		string(record.OutboxKindTaskLaunchExecution), launch.BindingID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("the release queued %d ends of the launch (%v), want none: it has no observed end time", queued, err)
	}
}

func newUnstartedLaunchRig(t *testing.T) (*backlogReopenRig, store.SavedTaskLaunch) {
	t.Helper()
	r := newBacklogReopenRig(t)
	st := r.w.bootStore
	refused := errors.New("the launcher did not prepare the resumed session")
	r.rt.OnSpawn = func(ctx context.Context) error {
		if _, task := taskLaunchFrom(ctx); task {
			return errors.Join(runtime.ErrTaskPreparation, refused)
		}
		return nil
	}
	r.reconcile("to take the task")
	snapshot, slot := r.read()
	started := r.w.applyTaskSnapshot(r.ctx, snapshot, r.client, nil)
	launch, found, err := st.LatestTaskLaunch(r.ctx, r.issue, slot.Key, slot.Attempt)
	if err != nil || !found || launch.ProcessLocator != nil || launch.EndedAt != nil {
		t.Fatalf("the refused start (%v) left launch %+v, found %t, error %v, want an open launch with no process", started, launch, found, err)
	}
	if launch.ProcessGeneration != 0 {
		if err := st.ClearUnstartedTaskProcess(r.ctx, launch, launch.ProcessGeneration); err != nil {
			held, _, _ := st.ReadClaim(r.ctx, launch.Claim)
			t.Fatalf("clear the process of the refused start of %+v, whose claim is %+v: %v", launch, held, err)
		}
	}
	if held := heldTaskLaunch(r, launch.Attempt, launch.Launch); held.Retired || held.EndedAt != nil || held.ScopeEndedAt != nil {
		t.Fatalf("Dispatch holds launch %d of attempt %s as %+v, want it confirmed and open", launch.Launch, launch.Attempt, held)
	}
	return r, launch
}

func releaseTheRetiredLaunch(r *backlogReopenRig, launch store.SavedTaskLaunch) {
	t := r.t
	t.Helper()
	st := r.w.bootStore
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "issue-pod", Kind: runtime.ProjectSandboxIssue,
		Issue: r.issue, Tree: r.issue, PodUID: "uid-release-pod", ConfiguredImage: true}}}
	sup := r.w.outbox.supervisor
	s := &supervision{cfg: config.Config{Project: "LEGION", PodUpdateGrace: time.Second, WorkerStopTimeout: 2 * time.Second},
		log: quietLogger(), plan: plan{project: r.w.projectID, release: &projectRelease{}}, supervisor: sup,
		runtime: releasePodRuntime{Runtime: r.rt, releasePods: pods}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: r.client, projectID: r.w.projectID, dispatchProject: "LEGION",
		log: quietLogger(), now: time.Now, records: record.NewStore(),
		outbox: &outbox{pool: st.Pool(), supervisor: sup, records: record.NewStore(), dispatchProject: "LEGION"}}
	releaser := newProjectReleaser(s, st, w)
	releaser.ctx = t.Context()
	f := &projectReleaseCustodyFixture{t: t, pods: pods, handler: api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: sup, BootTokens: api.NewBootTokens(st), Project: r.w.projectID, DispatchProject: "LEGION",
		OperatorToken: releaseCustodyOperator, Controller: st, Trees: st, Releaser: r.rt, Pool: st.Pool(),
		Record: record.NewStore(), Log: quietLogger(), ProjectRelease: releaser,
	}).Handler}
	f.start()
	result := f.result().Result
	if len(result.Sandboxes) != 1 || result.Sandboxes[0].Outcome == api.ReleaseLeft {
		t.Fatalf("the release of the pod = %+v, want the pod released", result)
	}
	pods.mu.Lock()
	deleted := slices.Clone(pods.deleted)
	pods.mu.Unlock()
	if !slices.Equal(deleted, []string{r.issue}) {
		t.Fatalf("deleted pods = %v, want the issue's pod once", deleted)
	}
	if _, opened := r.read(); opened.ClosedAt != nil {
		t.Fatalf("the release left the task closed: %+v", opened)
	}
	if held := heldTaskLaunch(r, launch.Attempt, launch.Launch); !held.Retired || held.EndedAt != nil || held.ScopeEndedAt != nil {
		t.Fatalf("Dispatch holds the launch as %+v, want it retired with no end", held)
	}
	if ended, err := st.ReadTaskLaunch(r.ctx, launch.TaskLaunch, launch.TeamRun); err != nil || ended.EndedAt == nil {
		t.Fatalf("the daemon holds the launch as %+v, %v, want it ended", ended, err)
	}
}

func heldTaskLaunch(r *backlogReopenRig, attempt string, number uint64) dispatch.WorkflowLaunch {
	r.t.Helper()
	snapshot, _ := r.read()
	held, found := taskAttemptOf(snapshot, attempt)
	if !found {
		r.t.Fatalf("Dispatch holds no attempt %s: %+v", attempt, snapshot.Attempts)
	}
	for _, launch := range held.Launches {
		if launch.Number == number {
			return launch
		}
	}
	r.t.Fatalf("Dispatch holds no launch %d of attempt %s: %+v", number, attempt, held.Launches)
	return dispatch.WorkflowLaunch{}
}
