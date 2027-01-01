package daemon

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
		repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
			t.Fatal("an outside task's pod preparation reread the cached role listing")
			return nil, nil
		},
	}
	prepared := 0
	location := runtime.Locator{Claim: worker, Sandbox: &runtime.SandboxLocator{PodUID: "task-pod", Generation: 3}}
	ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
		Definition: dispatch.WorkflowTask{Role: string(role)}, Placement: report.Placement{Repository: repository.String()},
		Snapshot: dispatch.WorkflowSnapshot{Issue: source}, Outside: true, WorkerIssue: issue, DefaultBranch: "main", PodUID: "task-pod",
		RepositoryRole: &stepplan.PlanRole{Name: string(role), Type: stepplan.TypeTesting, Model: model, Prompt: "Check the original work."},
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

func TestAttestingWithAnImplementationRolePreparesTheCheckedRevision(t *testing.T) {
	t.Parallel()
	const project, issue, model = "s1", "WORK-1", "test-provider/model"
	const customPrompt = "Read the patch and report whether it preserves the contract."
	head := strings.Repeat("a", 40)
	for _, role := range []claim.Role{claim.RoleImplementer, "repo-checker"} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			builder := specs{
				stateDir: t.TempDir(), project: project, runtimeName: "kubernetes", prompts: composer, models: []string{model},
				repositoryRoles: func(_ context.Context, repo ghrepo.Repository, _ string) ([]stepplan.PlanRole, error) {
					if repo.String() != "acme/source" {
						t.Fatalf("role lookup used the wrong repository: %s", repo)
					}
					return []stepplan.PlanRole{{Name: string(role), Type: stepplan.TypeImplementation, Model: model, Prompt: customPrompt}}, nil
				},
			}
			definition := dispatch.WorkflowTask{Role: string(role), Attests: []string{"a"}, Model: model}
			if role == claim.RoleImplementer {
				definition.Type = "implementation"
			}
			placement := report.Placement{Workspace: "worktree", PlaceKey: "a", Repository: "acme/source", Revision: head}
			ctx := withTaskLaunch(t.Context(), taskLaunchSpec{Definition: definition, Placement: placement})
			worker, err := claim.NewToken(project, issue, role)
			if err != nil {
				t.Fatal(err)
			}
			spec, err := builder.SpawnSpec(ctx, supervise.Claim{Token: worker, Issue: issue, Tree: issue, Role: role})
			if err != nil {
				t.Fatal(err)
			}
			if spec.RoleType != "implementation" || spec.Model != model {
				t.Errorf("prepared role type and model = %q and %q, want implementation and %s", spec.RoleType, spec.Model, model)
			}
			if spec.PhaseCommits.Commits || spec.TaskWorktree == nil || spec.TaskWorktree.Revision != head {
				t.Errorf("checker launch has commit instructions or lost the exact assigned revision: %+v / %+v", spec.PhaseCommits, spec.TaskWorktree)
			}
			if role == "repo-checker" {
				var prompt string
				for _, path := range spec.Prompt.RolePromptPaths {
					text, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					prompt += string(text)
				}
				if !strings.Contains(prompt, customPrompt) {
					t.Errorf("checker launch lost the repository role prompt")
				}
			}
		})
	}
}
