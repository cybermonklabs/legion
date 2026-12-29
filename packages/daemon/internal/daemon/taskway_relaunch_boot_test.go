package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestABootedCommandClaimDropsAnOldRelaunchWithoutALivingProcess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = taskLeftSpecs{Specs: r.sup.deps.Specs, repository: ghrepo.MustParse("acme/widgets")}
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, "booted-recovery")
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: claim.RoleImplementer, State: supervise.StateQueued, Generation: 1,
		EndedWork: supervise.EndedWork{Generation: 1, Cause: "the process died", Turn: true}}
	if _, err := st.AdmitClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaimAndDelivery(ctx, c, supervise.Delivery{ID: "relaunch:old-daemon", Task: "old daemon recovery", QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	m, release, found, err := r.sup.MachineOf(ctx, worker)
	if err != nil || !found {
		t.Fatalf("boot: found=%t err=%v", found, err)
	}
	defer release()
	registry := taskway.NewRegistry()
	if err := restoreAgentRuns(ctx, st, []supervise.Claim{m.Claim()}, config.Config{ACPRoles: []claim.Role{claim.RoleImplementer}}, registry); err != nil {
		t.Fatal(err)
	}
	if _, held := registry.AgentRun(worker); held {
		t.Fatal("control: no living process may have a current run")
	}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, r.sup.post, st, time.Now, quietLogger())
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker); err != nil {
		t.Fatal(err)
	}
	board := &taskwayRelaunchBoard{store: st, texts: map[claim.TaskLaunch]*report.SavedTaskText{}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, agentRuns: runs, agentProgramRole: func(claim.Role) bool { return true }}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true, Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.runSelectedTask(ctx, board, snapshot, slot, attempt); err != nil {
		t.Fatal(err)
	}
	got := m.Claim()
	if got.Pending != nil || got.Locator == nil || got.Generation != 2 {
		t.Fatalf("old recovery blocked next process: generation=%d locator=%+v pending=%+v", got.Generation, got.Locator, got.Pending)
	}
	if got.EndedWork.Told {
		t.Fatal("old-way interruption was marked told by the agent runner")
	}
}
