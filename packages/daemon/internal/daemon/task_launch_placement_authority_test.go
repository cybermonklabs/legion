package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTaskLaunchKeepsPlacementOnlyInDispatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	const task, role = "test", "critic"
	const repo = "acme/widgets"
	const head = "0123456789abcdef0123456789abcdef01234567"
	const base = "1123456789abcdef0123456789abcdef01234567"
	const marker = "confirmed-native-tester-prompt"
	const readiness = 6
	var prepared []string
	var legacyReads int
	builder := planCriticSpecs(t, r.project, custodyTestIssue, planwords.TypeTesting, marker,
		func(context.Context, string, claim.Role, claim.Token, time.Time) (string, string, error) {
			legacyReads++
			return head, base, nil
		}, &prepared)
	builder.models = []string{"m-plan"}
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = builder
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, readiness)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	definition := dispatch.WorkflowTask{ID: task, Role: role, Type: string(planwords.TypeTesting), Model: "m-plan",
		RolePrompt: new("# Critic\n\n" + marker), Repository: repo, PullRequest: 41}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: 41, Head: head, Base: base}},
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
			Definition: definition, Current: true}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: readiness}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("the refused tester confirmation started %d processes", len(calls))
	}
	client.acceptedRevision = readiness
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 1 || client.confirmations == 0 {
		t.Fatalf("the tester started %d processes after %d accepted confirmations, want one confirmed launch", len(calls), client.confirmations)
	}
	spec := calls[0].Spec
	requirePlanCriticLaunch(t, "the confirmed native tester", spec, marker)
	if spec.Role != role || spec.ReviewHead != head || spec.ReviewBase != base || legacyReads != 0 {
		t.Fatalf("the confirmed launch is role %s at %q..%q with %d legacy reads, want %s at %s..%s without a legacy read",
			spec.Role, spec.ReviewBase, spec.ReviewHead, legacyReads, role, base, head)
	}
	if spec.Env[workspace.ReviewHeadEnv] != head || spec.Env[workspace.ReviewBaseEnv] != base {
		t.Fatalf("the tester's launch environment gives %q..%q, want %s..%s",
			spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewHeadEnv], base, head)
	}
	var localPlacement bool
	var generation uint64
	if err := st.Pool().QueryRow(ctx, `select to_jsonb(l) ? 'placement', process_generation from task_agent_launches l
		where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = 1`, custodyTestIssue, task, custodyTestAttempt).
		Scan(&localPlacement, &generation); err != nil {
		t.Fatal(err)
	}
	if generation == 0 || generation != spec.Generation || localPlacement {
		t.Fatalf("local custody has process generation %d and placement column %t, want generation %d with placement kept in Dispatch",
			generation, localPlacement, spec.Generation)
	}
}

type custodyPlacementSpecs struct{}

func (custodyPlacementSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := (outboxSpecs{}).SpawnSpec(ctx, c)
	if launch, found := taskLaunchFrom(ctx); found {
		spec.ReviewHead = launch.Placement.Revision
	}
	return spec, err
}
