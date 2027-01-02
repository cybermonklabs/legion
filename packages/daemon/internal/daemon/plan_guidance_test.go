package daemon

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestOnlyAnOwnersPromptHoldsThePlanGuidance(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	stateDir := t.TempDir()
	const (
		planted           = "Plant 7f3a: give each review to another model family."
		deployment        = "Deployment rule 7f3a."
		name, kind, model = "zqplantedrole", "zqplantedtype", "zqplantedmodel"
		rolesDir          = "/repos/acme/widgets/contents/.legion/roles"
	)
	if err := config.WritePlanGuidance([]byte(planted+"\n"), stateDir, "s1"); err != nil {
		t.Fatalf("WritePlanGuidance: %v", err)
	}
	guidance := config.PlanGuidanceCopy(stateDir)
	data, err := os.ReadFile(guidance)
	if err != nil {
		t.Fatal(err)
	}
	guidanceText := strings.TrimRight(string(data), "\n")
	header, _, _ := strings.Cut(guidanceText, "\n")
	if strings.TrimSpace(header) == "" || strings.Contains(header, planted) {
		t.Fatalf("the guidance's copy %q opens with no header line of its own", guidanceText)
	}
	if err := config.WriteDeploymentInstructions([]byte(deployment+"\n"), stateDir, "s1"); err != nil {
		t.Fatalf("WriteDeploymentInstructions: %v", err)
	}
	instructions := config.DeploymentInstructionsCopy(stateDir)

	github := newRoleFileGitHub(t, map[string]string{
		rolesDir + "@" + mainHead:     `[{"name":"` + name + `.md","type":"file"}]`,
		rolesDir + "/" + name + ".md": "---\ntype: " + kind + "\nmodel: " + model + "\n---\n# Planted 7f3a\n\nProbe the change.\n",
	})
	roleFiles := newTestRoleFiles(github, nil, &bytes.Buffer{})
	repo := ghrepo.MustParse("acme/widgets")
	catalogue, err := roleFiles.definedRoles(context.Background(), repo, "main")
	if err != nil || len(catalogue) != 1 || catalogue[0].Name != name || catalogue[0].Type != kind || catalogue[0].Model != model {
		t.Fatalf("the repository fixture's roles = %+v, %v; want the planted role %s of type %s on %s", catalogue, err, name, kind, model)
	}
	own := catalogue[0]
	var resolutions []string
	resolve := func(ctx context.Context, read ghrepo.Repository, branch string) ([]stepplan.PlanRole, error) {
		resolutions = append(resolutions, read.String()+" at "+branch)
		return roleFiles.definedRoles(ctx, read, branch)
	}
	build := func(guidance string) specs {
		return specs{stateDir: stateDir, project: "s1", prompts: composer, instructions: instructions, planGuidance: guidance, appOwners: noAppOwners,
			models: []string{model},
			repository: func(context.Context, string) (launchRepository, error) {
				return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
			},
			repositoryRoles: resolve,
			planRole:        planRoleOn("S1-2", record.PlanRole{Role: own.Name, Type: own.Type, Model: own.Model, Prompt: own.Prompt})}
	}
	builds := []struct {
		name string
		s    specs
	}{
		{"with", build(guidance)},
		{"without", build("")},
	}
	const retroTask = claim.RetroTaskPrefix + "delivery"
	launches := []struct {
		name, issue string
		role        claim.Role
		owner       bool
		retro       bool
	}{
		{name: "the root architect", issue: "S1-1", role: claim.RoleArchitect, owner: true},
		{name: "a sub-architect", issue: "S1-2", role: claim.RoleArchitect, owner: true},
		{name: "the planner", issue: "S1-2", role: claim.RolePlanner},
		{name: "the implementer", issue: "S1-2", role: claim.RoleImplementer},
		{name: "the tester", issue: "S1-2", role: claim.RoleTester},
		{name: "the reviewer", issue: "S1-2", role: claim.RoleReviewer},
		{name: "the merger", issue: "S1-2", role: claim.RoleMerger},
		{name: "the retro of a delivery", issue: "S1-2", role: claim.RoleRetro, retro: true},
		{name: "the role the repository defines", issue: "S1-2", role: name},
		{name: "the controller", role: claim.RoleController},
	}
	plantedRole := name + " (" + kind + ")"
	composed := map[string]map[string]string{}
	for _, build := range builds {
		composed[build.name] = map[string]string{}
		for _, launch := range launches {
			t.Run(build.name+"/"+launch.name, func(t *testing.T) {
				ctx := context.Background()
				c := supervise.Claim{Token: claim.ControllerToken("s1"), Role: claim.RoleController}
				if launch.role != claim.RoleController {
					token, err := claim.NewToken("s1", launch.issue, launch.role)
					if err != nil {
						t.Fatal(err)
					}
					c = supervise.Claim{Token: token, Issue: launch.issue, Tree: "S1-1", Role: launch.role}
				}
				if launch.retro {
					ctx = withTaskLaunch(ctx, taskLaunchSpec{Definition: dispatch.WorkflowTask{ID: retroTask, BlockID: retroTask, Role: string(launch.role)},
						Snapshot: dispatch.WorkflowSnapshot{Issue: launch.issue}})
				}
				before := len(resolutions)
				spec, err := build.s.SpawnSpec(ctx, c)
				if err != nil {
					t.Fatalf("SpawnSpec: %v", err)
				}
				resolved := slices.Clone(resolutions[before:])
				text, err := runtime.ComposePrompt(spec.Prompt)
				if err != nil {
					t.Fatalf("ComposePrompt: %v", err)
				}
				composed[build.name][launch.name] = text
				guided := build.name == "with" && launch.owner

				if !launch.owner && !strings.Contains(text, deployment) {
					t.Errorf("the prompt omits the deployment's instructions %q", deployment)
				}
				want := 0
				if guided {
					want = 1
				}
				for _, phrase := range []string{header, planted, guidanceText} {
					if held := strings.Count(text, phrase); held != want {
						t.Errorf("the prompt holds %q %d times, want %d: once in an owner's prompt of a deployment that sets the guidance, and nowhere else", phrase, held, want)
					}
				}
				if launch.owner {
					if held := strings.Count(text, plantedRole); held != 1 {
						t.Errorf("the %s build's composed prompt names %q %d times, want once: an owner is told its repository's planted role with its type whether or not the deployment sets the guidance", build.name, plantedRole, held)
					}
					if !slices.Equal(resolved, []string{"acme/widgets at main"}) {
						t.Errorf("the launch resolved its repository's roles as %q, want once, of acme/widgets at main, the issue's repository and branch", resolved)
					}
				}
				if !guided {
					return
				}
				addressing := spec.Prompt.Addressing
				addressingEnds := strings.Index(text, addressing) + len(addressing)
				deploymentStarts := strings.Index(text, deployment)
				for _, phrase := range []string{header, planted, guidanceText} {
					starts := strings.Index(text, phrase)
					if addressing == "" || strings.Count(text, addressing) != 1 || starts < addressingEnds || starts+len(phrase) > deploymentStarts {
						t.Errorf("%q is not between the launch's addressing and the deployment's instructions: the addressing (held %d times) ends at byte %d, it runs from %d to %d, the deployment's instructions start at %d",
							phrase, strings.Count(text, addressing), addressingEnds, starts, starts+len(phrase), deploymentStarts)
					}
				}
			})
		}
	}
	t.Run("an owner below the root is a child's architect while no sub-owner can be claimed", func(t *testing.T) {
		if token, err := claim.NewToken("s1", "S1-2", claim.RoleSubOwner); err == nil {
			t.Errorf("a sub-owner claim is now minted (%q), so this build composes no launch for one: add the sub-owner beside the architects above", token)
		}
	})
	for _, launch := range launches {
		if !launch.owner && composed["with"][launch.name] != composed["without"][launch.name] {
			t.Errorf("%s's prompt differs between a deployment that sets the plan guidance and one that sets none", launch.name)
		}
	}
}

func TestAnEditedPlanGuidanceReachesTheNextOwnersLaunchWithNoRestart(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.PlanGuidancePath = filepath.Join(t.TempDir(), "plan-guidance.md")
	writeInstructions(t, cfg.PlanGuidancePath, "Plant 1a2b: review on another family.\n")
	rt := newComposingRuntime(t)
	d, logs := startLogging(t, cfg, rt)

	first := d.spawn(architect())
	if prompt := rt.prompt(first); !strings.Contains(prompt, "Plant 1a2b") {
		t.Fatalf("the root architect's first launch holds no guidance:\n%s", prompt)
	}

	writeInstructions(t, cfg.PlanGuidancePath, "Plant 3c4d: review on the same family.\n")
	next := rt.prompt(d.spawn(worker("LEGION-2", claim.RoleArchitect)))
	if !strings.Contains(next, "Plant 3c4d") || strings.Contains(next, "Plant 1a2b") {
		t.Errorf("the sub-architect launched after the edit holds the guidance boot read, want the edited one:\n%s", next)
	}
	if running := rt.prompt(first); !strings.Contains(running, "Plant 1a2b") || strings.Contains(running, "Plant 3c4d") {
		t.Errorf("the root architect, already running, has a prompt other than the one it launched with:\n%s", running)
	}
	if count, _ := boots(t, cfg); count != 1 {
		t.Errorf("boots = %d, want 1: the edit reached the launch with no restart", count)
	}
	if lines := loggedLines(t, logs.String(), instructionsEditedLine); len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["file"] != cfg.PlanGuidancePath {
		t.Errorf("lines saying %q = %v, want one at INFO naming %s", instructionsEditedLine, lines, cfg.PlanGuidancePath)
	}

	writeInstructions(t, cfg.PlanGuidancePath, "  \n")
	if blank := rt.prompt(d.spawn(worker("LEGION-3", claim.RoleArchitect))); !strings.Contains(blank, "Plant 3c4d") {
		t.Errorf("the owner launched after a blank edit holds no guidance, want the text last read:\n%s", blank)
	}
	lines := loggedLines(t, logs.String(), instructionsKeptLine)
	if len(lines) != 1 {
		t.Fatalf("lines saying %q = %v, want one", instructionsKeptLine, lines)
	}
	if cause, _ := lines[0]["error"].(string); lines[0]["level"] != "WARN" || lines[0]["file"] != cfg.PlanGuidancePath || !strings.Contains(cause, "is empty") {
		t.Errorf("the line saying %q is %v, want one at WARN naming %s and the refusal %q", instructionsKeptLine, lines[0], cfg.PlanGuidancePath, "is empty")
	}
}
