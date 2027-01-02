package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type r27RetainedCase struct {
	ID, Role, Revision string
	Phase              string `json:"retained_phase"`
	TaskInput          string `json:"task_input"`
}

func TestR27RenderRetainedPhase(t *testing.T) {
	const project, issue = "r27", "R27-1"
	const model = "gpt-6.2-sol-daybreak"
	repo := ghrepo.MustParse("example/widgets")
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	builder := specs{
		project: project, runtimeName: "kubernetes", prompts: composer,
		models: []string{model}, backendFor: func(claim.Role) runtime.Backend { return runtime.BackendOmp },
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
	}
	data, err := os.ReadFile(os.Getenv("R27_CLEANUP_CASES"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []r27RetainedCase
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) != 3 {
		t.Fatalf("read cleanup cases: %v (count %d)", err, len(cases))
	}
	for _, testCase := range cases {
		t.Run(testCase.ID, func(t *testing.T) {
			role, at := claim.Role(testCase.Role), phase.Phase(testCase.Phase)
			token, err := claim.NewToken(project, issue, role)
			if err != nil {
				t.Fatal(err)
			}
			issueRecord := record.Issue{Key: issue, Project: "R27", Title: "Widget inspection", Repo: repo.String(), DefaultBranch: "main", Phase: at}
			text := workflow.RenderR27RetainedWorkflowTask(issueRecord, at, testCase.TaskInput)
			worker := supervise.Claim{Token: token, Issue: issue, Tree: issue, Role: role, Generation: 1}
			if role != claim.RoleArchitect {
				worker.ReviewLaunchHead = testCase.Revision
			}
			delivery := supervise.Delivery{ID: "retained-phase-r27", Task: text, Phase: at, Role: role, Generation: 1, PhaseAssignment: true}
			worker.Pending = &delivery
			spec, err := builder.SpawnSpec(t.Context(), worker)
			if err != nil {
				t.Fatal(err)
			}
			if spec.AgentProgram != "" || worker.Pending.TaskLaunch != nil {
				t.Fatal("the retained fixture has a bound task launch")
			}
			prompt, arms, err := runtime.ComposeLaunchPrompt(&spec)
			if err != nil || arms != "" || !strings.Contains(prompt, "**Manual checks.**") {
				t.Fatalf("render retained spawn prompt: %v", err)
			}
			brief := supervise.RenderR27RetainedPhaseDelivery(delivery, worker)
			if at == phase.Accepting {
				brief = workflow.WithOwnerAcceptanceGuidance(text)
				if !strings.Contains(brief, "`sign_off`") {
					t.Fatal("the retained architect brief has no owner acceptance guidance")
				}
			} else if !strings.Contains(brief, "**Verify neutral cleanup.**") || !strings.Contains(brief, "**Handoff.**") {
				t.Fatal("the retained worker brief has no phase cleanup or handoff guidance")
			}
			if strings.Contains(brief, "Task report identity:") || !strings.Contains(brief, testCase.Revision) {
				t.Fatal("the brief mixes a native report identity into retained work or omits its selected revision")
			}
			for kind, content := range map[string]string{"system": prompt, "brief": brief} {
				path := filepath.Join(os.Getenv("R27_RENDER_OUT"), testCase.ID+"."+kind+".md")
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("retained %s: %d system bytes, %d brief bytes", role, len(prompt), len(brief))
		})
	}
}
