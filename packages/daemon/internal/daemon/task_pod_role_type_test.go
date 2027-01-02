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

func TestProducerAttesterUsesTheCheckerPromptUnderARepositoryOverlay(t *testing.T) {
	t.Parallel()
	const project, issue = "s1", "WORK-1"
	const repositoryText = "Inspect the output of the repository's trial build."
	const checkerHeading = "# Check the assigned work"
	for _, tc := range []struct {
		name, roleFile string
		wantChecker    bool
	}{
		{name: "no role file", wantChecker: true},
		{name: "implicit overlay", roleFile: repositoryText, wantChecker: true},
		{name: "explicit overlay", roleFile: "---\nmode: overlay\n---\n" + repositoryText, wantChecker: true},
		{name: "replacement", roleFile: "---\nmode: replace\n---\n" + repositoryText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			composer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewComment})
			if err != nil {
				t.Fatal(err)
			}
			commandComposer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewComment, TaskByCommand: true})
			if err != nil {
				t.Fatal(err)
			}
			for _, byCommand := range []bool{false, true} {
				builder := specs{project: project, runtimeName: "kubernetes", prompts: composer,
					commandPrompts: commandComposer,
					backendFor:     func(claim.Role) runtime.Backend { return runtime.BackendClaude },
					agentRole:      func(claim.Role) bool { return byCommand },
					roleFile: func(context.Context, ghrepo.Repository, string, claim.Role) (prompts.RepositoryRole, error) {
						return prompts.ParseRepositoryRole(tc.roleFile)
					},
				}
				role := claim.RoleImplementer
				worker, err := claim.NewToken(project, issue, role)
				if err != nil {
					t.Fatal(err)
				}
				definition := dispatch.WorkflowTask{Role: string(role), Attests: []string{"a"}}
				ctx := withTaskLaunch(t.Context(), taskLaunchSpec{Definition: definition,
					Placement: report.Placement{Repository: "acme/source", Revision: strings.Repeat("a", 40)}})
				spec, err := builder.SpawnSpec(ctx, supervise.Claim{Token: worker, Issue: issue, Tree: issue, Role: role})
				if err != nil {
					t.Fatal(err)
				}
				if (spec.AgentProgram != "") != byCommand {
					t.Fatalf("worker agent program = %q, command delivery = %t", spec.AgentProgram, byCommand)
				}
				text, err := runtime.ComposePrompt(spec.Prompt)
				if err != nil {
					t.Fatal(err)
				}
				base, overlay := strings.Index(text, checkerHeading), strings.Index(text, repositoryText)
				t.Logf("command delivery %t: checker base at %d, repository instructions at %d", byCommand, base, overlay)
				if (base >= 0) != tc.wantChecker || (overlay >= 0) != (tc.roleFile != "") ||
					(tc.wantChecker && overlay >= 0 && overlay < base) || strings.Contains(text, "# Implementer") {
					t.Errorf("role file mode %q selected the wrong worker instructions", tc.name)
				}
				if !strings.Contains(text, "Do not pass work you wrote") {
					t.Errorf("role file mode %q lost the prohibition on self-passes", tc.name)
				}
				if !strings.Contains(text, "independent subagent review") || !strings.Contains(text, "keep the tested revision") {
					t.Errorf("role file mode %q lost independent cleanup review or the tested-revision rule", tc.name)
				}
				if problem := attesterManualCheckProblem(spec.Prompt.Addressing); problem != "" {
					t.Errorf("command delivery %t: %s", byCommand, problem)
				}
			}
		})
	}
}

func TestAttestingTesterAndReviewerOnlyRunAssignedManualChecks(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		for _, mode := range []struct {
			name      string
			byCommand bool
		}{{name: "legacy"}, {name: "task_by_command", byCommand: true}} {
			t.Run(string(role)+"/"+mode.name, func(t *testing.T) {
				const project, issue = "s1", "WORK-1"
				composer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewComment, TaskByCommand: mode.byCommand})
				if err != nil {
					t.Fatal(err)
				}
				builder := specs{project: project, runtimeName: "kubernetes", prompts: composer, commandPrompts: composer,
					backendFor: func(claim.Role) runtime.Backend { return runtime.BackendClaude },
					agentRole:  func(claim.Role) bool { return mode.byCommand },
				}
				token, err := claim.NewToken(project, issue, role)
				if err != nil {
					t.Fatal(err)
				}
				launch := taskLaunchSpec{
					Definition: dispatch.WorkflowTask{Role: string(role), Attests: []string{"a"}},
					Placement:  report.Placement{Repository: "acme/source", Revision: strings.Repeat("a", 40)},
				}
				spec, err := builder.SpawnSpec(withTaskLaunch(t.Context(), launch), supervise.Claim{Token: token, Issue: issue, Tree: issue, Role: role})
				if err != nil {
					t.Fatal(err)
				}
				if (spec.AgentProgram != "") != mode.byCommand {
					t.Fatalf("command delivery = %t, want %t", spec.AgentProgram != "", mode.byCommand)
				}
				composed, err := runtime.ComposePrompt(spec.Prompt)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(composed, "\n- **Manual checks.**") {
					t.Error("the composed prompt lacks the section named by the launch instruction")
				}
				if problem := attesterManualCheckProblem(spec.Prompt.Addressing); problem != "" {
					t.Error(problem)
				}
			})
		}
	}
}

func attesterManualCheckProblem(addressing string) string {
	assignedOrder := false
	for _, sentence := range strings.Split(strings.ToLower(addressing), ".") {
		sentence = strings.Join(strings.Fields(sentence), " ")
		if strings.HasPrefix(sentence, "also run them ") && assignedOrder {
			return "launch gave an unconditional manual check order"
		}
		if !strings.HasPrefix(sentence, "run ") || !strings.Contains(sentence, "manual checks") {
			continue
		}
		order, condition, conditional := strings.Cut(sentence, " where ")
		if !conditional {
			order, condition, conditional = strings.Cut(sentence, " when ")
		}
		if !conditional || !strings.Contains(order, "assigned revision") ||
			!strings.Contains(condition, "manual checks") || !strings.Contains(condition, " assigns ") {
			return "launch gave an unconditional manual check order"
		}
		assignedOrder = true
	}
	if !assignedOrder {
		return "launch omitted the manual check assignment"
	}
	return ""
}

func TestAttesterLaunchManualCheckGuardRejectsUnsafeOrders(t *testing.T) {
	t.Parallel()
	const scoped = "Run manual checks at the assigned revision only where the “Manual checks” section assigns them to this role."
	if problem := attesterManualCheckProblem(scoped); problem != "" {
		t.Fatalf("rejected an assignment-scoped order: %s", problem)
	}
	for _, tc := range []struct{ name, input, want string }{
		{"unconditional order alongside the valid one", scoped + " Run the applicable manual checks at the assigned revision.", "launch gave an unconditional manual check order"},
		{"override beside an assigned tester", scoped + " Also run them when a tester covers the work.", "launch gave an unconditional manual check order"},
		{"attesting branch suppressed", "Check the assigned work and report your verdict.", "launch omitted the manual check assignment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := attesterManualCheckProblem(tc.input); got != tc.want {
				t.Errorf("guard rejected with %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAttesterLaunchManualCheckGuardFixtures(t *testing.T) {
	t.Parallel()
	const assignment = "Run the applicable manual checks at the assigned revision where “Manual checks” assigns them to you"
	const unconditional = "launch gave an unconditional manual check order"
	for _, tc := range []struct{ id, input, want string }{
		{"F12", assignment + ". Run every applicable manual check yourself too.", unconditional},
		{"F13", assignment + ". You also run the applicable manual checks when a tester covers the work.", unconditional},
		{"F14", assignment + ". Also decide each manual check.", unconditional},
		{"K1", assignment + ", and also run the other applicable checks.", unconditional},
		{"K2", assignment + ". Rerun the check.", unconditional},
		{"P4", "Run every applicable manual check where “Manual checks” assigns them to you.", ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			if got := attesterManualCheckProblem(tc.input); got != tc.want {
				t.Errorf("guard returned %q, want %q for %q", got, tc.want, tc.input)
			}
		})
	}
}

// TestSupplementalAttesterLaunchFixtures checks extra orders and each named assignment section.
func TestSupplementalAttesterLaunchFixtures(t *testing.T) {
	t.Parallel()
	const assignment = "Run the applicable manual checks at the assigned revision where “Manual checks” assigns them to you"
	const unconditional = "launch gave an unconditional manual check order"
	for _, tc := range []struct{ id, text, want string }{
		{"H10", assignment + ". Never skip running the manual checks.", unconditional},
		{"H11", assignment + ", or whenever a tester covers the work.", unconditional},
		{"H12", assignment + ". Record the rest.", unconditional},
		{"H13", assignment + ". Run the others.", unconditional},
	} {
		t.Run(tc.id, func(t *testing.T) {
			if got := attesterManualCheckProblem(tc.text); got != tc.want {
				t.Errorf("guard returned %q, want %q for %q", got, tc.want, tc.text)
			}
		})
	}
	t.Run("H14", func(t *testing.T) {
		brief := assignment + ". Record each manual result where “Results” assigns it to you."
		if missing := missingAttesterManualCheckSection(brief, "\n- **Manual checks.**"); missing != "Results" {
			t.Errorf("missing launch section = %q, want Results", missing)
		}
	})
}

func missingAttesterManualCheckSection(_, composed string) string {
	if !strings.Contains(composed, "\n- **Manual checks.**") {
		return "Manual checks"
	}
	return ""
}
