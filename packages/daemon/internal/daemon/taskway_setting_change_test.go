package daemon

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestALiveProcessOfTodaysWayStillReceivesItsTaskAfterTheSettingChanges(t *testing.T) {
	for _, acp := range []bool{false, true} {
		t.Run(fmt.Sprintf("acp=%t", acp), func(t *testing.T) {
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
			worker, machine, conn := readyExecutionWorker(t, r, life.Epoch, "proof-worker")
			c := machine.Claim()
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			recordImportedQueuedStart(t, st, worker, claim.RoleImplementer, take.TeamRun)
			if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: worker, ID: bootStoreQueuedDelivery,
				Task: "the imported task", Generation: 1, Entry: 7, PlanTask: "build"}); err != nil {
				t.Fatal(err)
			}
			before := len(conn.Prompts())
			releaseHeld.Store(false)
			registry := taskway.NewRegistry()
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), registry, r.sup.post, st, time.Now, quietLogger())
			client := &commandTaskConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
				outbox: &outbox{supervisor: r.sup}, agentRuns: runs, agentProgramOf: agentPrograms(func(claim.Role) bool { return acp }, onClaudeCode)}
			attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: c.WorkingRepository.StringOrEmpty()}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); err != nil {
				t.Fatalf("run task: %v", err)
			}
			testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the live process to receive its next task", func() bool {
				return len(conn.Prompts()) == before+1
			})
			if got := conn.Prompts(); len(got) != before+1 {
				t.Fatalf("the live process received %d prompts after %d, want its next task delivered", len(got), before)
			}
			if len(client.saved) != 0 {
				t.Fatalf("saved %d command task texts for a process ordered with delivery", len(client.saved))
			}

		})
	}
}
