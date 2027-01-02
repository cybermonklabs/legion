package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type r27PromptCase struct {
	ID, Role, Revision, Head, Base, BaseCommit string
}

func TestR27RenderLaunch(t *testing.T) {
	const project, issue = "r27", "R27-1"
	const model = "gpt-6.2-sol-daybreak"
	repo := ghrepo.MustParse("example/widgets")
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	commandComposer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	builder := specs{
		project: project, runtimeName: "kubernetes", prompts: composer, commandPrompts: commandComposer,
		models: []string{model}, backendFor: func(claim.Role) runtime.Backend { return runtime.BackendOmp },
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
	}
	data, err := os.ReadFile(os.Getenv("R27_CASES"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []r27PromptCase
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read cases: %v (count %d)", err, len(cases))
	}
	for _, testCase := range cases {
		t.Run(testCase.ID, func(t *testing.T) {
			role := claim.Role(testCase.Role)
			token, err := claim.NewToken(project, issue, role)
			if err != nil {
				t.Fatal(err)
			}
			definition := dispatch.WorkflowTask{ID: string(role), BlockID: string(role), Role: string(role), Model: model}
			if role == claim.RoleTester || role == claim.RoleReviewer {
				definition.Attests = []string{"build"}
			}
			var pull dispatch.WorkflowPull
			row := fmt.Sprintf(`{"repository":%q,"number":17,"base":%q,"base_commit":%q,"head":%q}`, repo.String(), testCase.Base, testCase.BaseCommit, testCase.Head)
			if err := json.Unmarshal([]byte(row), &pull); err != nil {
				t.Fatal(err)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, PullRequests: []dispatch.WorkflowPull{pull}}
			placement := report.Placement{Repository: repo.String(), Revision: testCase.Revision, PullRequest: 17}
			useCommand := claim.ByCommand(role)
			way := &agentWay{}
			if useCommand {
				way.program = runtime.Backends[runtime.BackendOmp].AgentProgram
			}
			ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
				Definition: definition, Snapshot: snapshot, Placement: placement, Way: way,
			})
			spec, err := builder.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: issue, Tree: issue, Role: role})
			if err != nil {
				t.Fatal(err)
			}
			prompt, arms, err := runtime.ComposeLaunchPrompt(&spec)
			if err != nil || arms != "" || !strings.Contains(prompt, spec.Prompt.Addressing) {
				t.Fatalf("render spawn prompt: %v, unexpected arms: %t", err, arms != "")
			}
			if !strings.Contains(prompt, "**Base merge.**") || !strings.Contains(prompt, "Legion addressing:") {
				t.Fatal("rendered prompt is missing shared pod instructions or launch addressing")
			}
			attempt := dispatch.WorkflowAttempt{ID: "attempt-1", TaskKey: "default/" + definition.ID, Definition: definition}
			launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: definition.ID, Attempt: attempt.ID, Launch: 1}}
			brief, err := renderTaskLaunchBrief(snapshot, attempt, launch,
				report.Confirmation{Placement: &placement, ReviewBase: testCase.BaseCommit},
				taskTextOptions{TaskByCommand: spec.AgentProgram != ""})
			if err != nil {
				t.Fatal(err)
			}
			for kind, text := range map[string]string{"system": prompt, "brief": brief} {
				path := filepath.Join(os.Getenv("R27_RENDER_OUT"), testCase.ID+"."+kind+".md")
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("%s: %d system bytes, %d brief bytes, task by command %t", role, len(prompt), len(brief), spec.AgentProgram != "")
		})
	}
}
