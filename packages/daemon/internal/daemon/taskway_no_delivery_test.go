package daemon

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type commandTaskConfirmation struct{ taskConfirmationTestClient }

func (c *commandTaskConfirmation) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	word, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if binding.TaskText != nil {
		at := time.Now()
		word.TaskText = &report.SavedTaskText{BoundAt: &at}
	}
	return word, err
}

func TestAQueuedTaskOfAnAgentRunIsConsumedWithoutADelivery(t *testing.T) {
	t.Parallel()
	for _, ended := range []bool{false, true} {
		name := "reuse the running process"
		if ended {
			name = "start a new process"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.Specs = taskLeftSpecs{Specs: r.sup.deps.Specs, repository: ghrepo.MustParse("acme/widgets")}
			var releaseHeld atomic.Bool
			releaseHeld.Store(true)
			r.sup.deps.ProjectReleaseHolds = releaseHeld.Load
			life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			worker, machine, conn := readyExecutionWorker(t, r, life.Epoch, "command-worker")
			c := machine.Claim()
			if ended {
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				if err := machine.StopReadyTaskProcess(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			recordImportedQueuedStart(t, st, worker, take.TeamRun)
			if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: worker, ID: bootStoreQueuedDelivery,
				Task: "the imported task", Generation: 1, Entry: 7, PlanTask: "build"}); err != nil {
				t.Fatal(err)
			}
			if machine.Claim().Pending == nil {
				t.Fatal("the fixture queued no delivery")
			}
			if got := conn.Prompts(); len(got) != 0 {
				t.Fatalf("the held fixture already sent %d prompts", len(got))
			}
			releaseHeld.Store(false)
			registry := taskway.NewRegistry()
			registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), registry, r.sup.post, st, time.Now, quietLogger())
			client := &commandTaskConfirmation{taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
				outbox: &outbox{supervisor: r.sup}, agentRuns: runs, agentProgramRole: func(claim.Role) bool { return true }}
			attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: c.WorkingRepository.StringOrEmpty()}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); err != nil {
				held, readErr := st.TaskClaimLaunches(ctx, worker)
				t.Fatalf("run task: %v; claim %+v; launches %+v, %v", err, machine.Claim(), held, readErr)
			}
			if got := machine.Claim().Pending; got != nil {
				t.Fatalf("the agent run still holds a delivery: %+v", got)
			}
			persisted, found, err := st.ReadClaim(ctx, worker)
			if err != nil || !found || persisted.Pending != nil {
				t.Fatalf("the persisted queue is not consumed: found %t, pending %+v, %v", found, persisted.Pending, err)
			}
			if got := conn.Prompts(); len(got) != 0 {
				t.Fatalf("the agent run received %d prompts", len(got))
			}
			if ended && machine.Claim().Generation <= c.Generation {
				t.Fatal("consuming the queued task prevented its process from starting")
			}
		})
	}
}
