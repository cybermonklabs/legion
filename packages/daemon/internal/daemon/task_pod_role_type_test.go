package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestTaskPodPreparationReceivesTheResolvedRepositoryRoleType(t *testing.T) {
	t.Parallel()
	const project, issue, source = "s1", "WORK-1", "SOURCE-17"
	const role claim.Role = "checker"
	const model = "test-provider/model"
	repository := ghrepo.MustParse("acme/source")
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	builder := specs{
		stateDir: t.TempDir(), project: project, runtimeName: "kubernetes", prompts: composer, models: []string{model},
		repositoryRoles: func(_ context.Context, repo ghrepo.Repository, ref string) ([]stepplan.PlanRole, error) {
			if repo != repository || ref != "main" {
				t.Fatalf("the task's role came from %s at %s", repo, ref)
			}
			return []stepplan.PlanRole{{Name: string(role), Type: stepplan.TypeTesting, Model: model, Prompt: "Check the original work."}}, nil
		},
	}
	prepared := 0
	location := runtime.Locator{Claim: worker, Sandbox: &runtime.SandboxLocator{PodUID: "task-pod", Generation: 3}}
	ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
		Definition: dispatch.WorkflowTask{Role: string(role)}, Placement: report.Placement{Repository: repository.String()},
		Snapshot: dispatch.WorkflowSnapshot{Issue: source}, Outside: true, WorkerIssue: issue, DefaultBranch: "main", PodUID: "task-pod",
		PreparePod: func(_ context.Context, loc runtime.Locator, roleType string) error {
			prepared++
			if roleType != "testing" || loc.Claim != worker || loc.Sandbox.PodUID != "task-pod" || loc.Sandbox.Generation != 3 {
				t.Fatalf("pod preflight received role type %q and locator %+v", roleType, loc)
			}
			return nil
		},
	})
	spec, err := builder.SpawnSpec(ctx, supervise.Claim{Token: worker, Issue: issue, Tree: issue, Role: role})
	if err != nil {
		t.Fatal(err)
	}
	if prepared != 0 || spec.PrepareTaskPodStart == nil {
		t.Fatal("building the spawn spec must retain the selected pod's deferred preflight")
	}
	if err := spec.PrepareTaskPodStart(ctx, location); err != nil || prepared != 1 {
		t.Fatalf("pod preflight calls = %d, error = %v, want one successful call", prepared, err)
	}
}
