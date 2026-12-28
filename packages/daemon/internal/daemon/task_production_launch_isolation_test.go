package daemon

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestNativeProductionLaunchLeavesReviewerWorkspaceUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo, reviewerAgent, model = "acme/widgets", "review-worker", "first/first-model"
	const task = "generated/production/1/default/second"
	const pull = 42
	head, merge := strings.Repeat("a", 40), strings.Repeat("b", 40)
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	stateDir := t.TempDir()
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, prompts: composer, models: []string{model}}
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.AgentToken(r.project, custodyTestIssue, reviewerAgent)
	if err != nil {
		t.Fatal(err)
	}
	prior, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: reviewer, Project: r.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: claim.RoleReviewer,
		State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	reviewerConn := fake.NewConn()
	r.conns.Register(reviewer, reviewerConn)
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	reviewSpec := taskLaunchSpec{Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer",
		Agent: reviewerAgent, Repository: repo, Model: model}, Placement: place}
	if err := prior.Handle(withTaskLaunch(ctx, reviewSpec), supervise.RequestSpawn{Claim: reviewer}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(reviewer, prior)
	before := prior.Claim()
	if before.Session == "" || before.Locator == nil {
		t.Fatalf("the reviewer has no live session: %+v", before)
	}

	// Each fake channel must observe a read before its absence can establish isolation.
	_, _ = reviewerConn.WorkspaceWork(ctx, custodyTestIssue, time.Second, nil)
	_, _ = r.rt.WorkspaceWork(ctx, custodyTestIssue, reviewer, nil)
	_, _ = r.rt.PodWorkspaceWork(ctx, custodyTestIssue, nil)
	workspaceReads := func() [3]int {
		return [3]int{len(reviewerConn.WorkspaceWorkReads()), len(r.rt.CallsOf("WorkspaceWork")), len(r.rt.CallsOf("PodWorkspaceWork"))}
	}
	baseline := workspaceReads()
	if baseline != [3]int{1, 1, 1} {
		t.Fatalf("the three workspace controls recorded %v, want one read per channel", baseline)
	}

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: "tester", Type: "production", Repository: repo, PullRequest: pull, Model: model}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Definition: definition, Current: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{attempt}, PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: pull,
			Head: head, Merge: merge, State: "merged", Base: "main", Protected: true}}}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	place.Revision, place.PullRequest = merge, pull
	client := &nativeProductionLaunchDispatch{team: take.TeamRun, placement: place}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || launch.Claim == reviewer || launch.Launch != 1 || launch.BindingID == "" ||
		launch.ProcessGeneration == 0 || launch.ProcessLocator == nil || launch.ProcessLocator.Claim != launch.Claim {
		t.Fatalf("production verification did not start a distinct, bound worker: %+v found=%t err=%v", launch, found, err)
	}
	spawns := r.rt.CallsOf("Spawn")
	if len(spawns) != 2 || spawns[1].Spec.Claim != launch.Claim || spawns[1].Spec.Role != claim.RoleTester ||
		spawns[1].Spec.Generation != launch.ProcessGeneration || spawns[1].Spec.Model != model ||
		spawns[1].Spec.ReviewHead != merge || spawns[1].Spec.Repository.String() != repo {
		t.Fatalf("expected the reviewer and one production tester at %s with model %s, got %+v", merge, model, spawns)
	}
	after := prior.Claim()
	if after.Session != before.Session || !reflect.DeepEqual(before.Locator, after.Locator) ||
		len(reviewerConn.Prompts()) != 0 || len(r.rt.CallsOf("Stop")) != 0 {
		t.Fatalf("the production launch disturbed the reviewer: before %+v, after %+v", before, after)
	}
	if afterReads := workspaceReads(); afterReads != baseline {
		t.Fatalf("the production launch read the reviewer workspace: before %v, after %v", baseline, afterReads)
	}
}

type nativeProductionLaunchDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	team      string
	placement report.Placement
}

func (d *nativeProductionLaunchDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || number != 1 || binding.TeamRun != d.team ||
		binding.BindingID == "" || binding.ReadinessRevision != 6 || binding.Session != "" ||
		binding.Repository != d.placement.Repository || binding.PullRequest != d.placement.PullRequest || binding.Revision != d.placement.Revision {
		return report.Confirmation{}, fmt.Errorf("confirmation did not name the exact fresh production launch: %+v", binding)
	}
	return report.Confirmation{Placement: &d.placement}, nil
}
