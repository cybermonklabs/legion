package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTaskLaunchKeepsPlacementOnlyInDispatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = custodyPlacementSpecs{}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	const repo = "acme/widgets"
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	client := &custodyPlacementClient{taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	definition := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Repository: repo, PullRequest: 41}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: 41, Head: head}},
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun,
			Definition: definition, Current: true}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 1 || calls[0].Spec.ReviewHead != head {
		t.Fatalf("runtime launches = %+v, want exactly one using Dispatch's confirmed revision %s", calls, head)
	}
	var localPlacement bool
	var generation uint64
	if err := st.Pool().QueryRow(ctx, `select to_jsonb(l) ? 'placement', process_generation from task_agent_launches l
		where issue = $1 and task_key = 'review' and attempt = $2::uuid and launch = 1`, custodyTestIssue, custodyTestAttempt).
		Scan(&localPlacement, &generation); err != nil {
		t.Fatal(err)
	}
	if generation == 0 || localPlacement {
		t.Fatalf("local custody has process generation %d and placement column %t, want a process generation with placement kept in Dispatch", generation, localPlacement)
	}
}

type custodyPlacementClient struct{ taskConfirmationTestClient }

func (c *custodyPlacementClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil {
		confirmed.Placement = &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository,
			Revision: binding.Revision, PullRequest: binding.PullRequest}
	}
	return confirmed, err
}

type custodyPlacementSpecs struct{}

func (custodyPlacementSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := (outboxSpecs{}).SpawnSpec(ctx, c)
	if launch, found := taskLaunchFrom(ctx); found {
		spec.ReviewHead = launch.Placement.Revision
		if launch.Placement.Repository != "" {
			repository, parseErr := ghrepo.Parse("the test placement's repository", launch.Placement.Repository)
			spec.Repository, err = repository, errors.Join(err, parseErr)
		}
	}
	return spec, err
}
