package daemon

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTaskPodPreparationReceivesTheResolvedRepositoryRoleType(t *testing.T) {
	t.Parallel()
	const project, issue, source = "s1", "WORK-1", "SOURCE-17"
	const role claim.Role = "checker"
	const model = "test-provider/model"
	const instructions = "Check the original work for a regression."
	const directory = "/repos/acme/widgets/contents/.legion/roles"
	repository := ghrepo.MustParse("acme/widgets")
	github := newRoleFileGitHub(t, map[string]string{
		directory + "@" + mainHead:            `[{"name":"checker.md","type":"file"}]`,
		directory + "/checker.md@" + mainHead: "---\ntype: testing\nmodel: " + model + "\n---\n" + instructions,
	})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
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
		repository: func(_ context.Context, key string) (launchRepository, error) {
			if key != issue {
				t.Fatalf("checked the repository of %s, want the taking team %s", key, issue)
			}
			return launchRepository{Repo: ghrepo.MustParse("acme/team"), DefaultBranch: "main"}, nil
		},
		repositoryRoles: files.definedRoles,
	}
	prepared := 0
	location := runtime.Locator{Claim: worker, Sandbox: &runtime.SandboxLocator{PodUID: "task-pod", Generation: 3}}
	ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
		Task: "check", Definition: dispatch.WorkflowTask{Role: string(role)},
		Placement: report.Placement{Workspace: "pod", PlaceKey: source + "/check", Repository: repository.String(), Revision: placedRevision},
		Snapshot:  dispatch.WorkflowSnapshot{Issue: source}, Outside: true, WorkerIssue: issue, DefaultBranch: "main",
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
	if !spec.PlanRole || spec.RoleType != "testing" || spec.Place.Kind != runtime.PlacePod || spec.TaskPodUID != "" {
		t.Fatalf("source-only checker spec = role type %q, place %+v, pod UID %q; want testing in its own keyed pod", spec.RoleType, spec.Place, spec.TaskPodUID)
	}
	prompt, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil || !strings.Contains(prompt, instructions) || spec.Model != model {
		t.Fatalf("the checker did not get its repository prompt and %q model: %v", model, err)
	}
	if want := (runtime.TaskGitHubRole{App: "review", Profile: "architect"}); spec.TaskRepositoryCredential == nil || *spec.TaskRepositoryCredential != want {
		t.Fatalf("checker credential = %+v, want its existing %s App/%s profile", spec.TaskRepositoryCredential, want.App, want.Profile)
	}
	if prepared != 0 || spec.PrepareTaskPodStart == nil {
		t.Fatal("building the spawn spec must retain the selected pod's deferred preflight")
	}
	if err := spec.PrepareTaskPodStart(ctx, location); err != nil || prepared != 1 {
		t.Fatalf("pod preflight calls = %d, error = %v, want one successful call", prepared, err)
	}
}
