package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEveryOwnersPromptHoldsThePlantedRoleWithAndWithoutThePlanGuidance(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	stateDir := t.TempDir()
	const (
		sentence          = "Plant 5e9b: give each review to another model family."
		name, kind, model = "zqplantedrole", "zqplantedtype", "zqplantedmodel"
	)
	if err := config.WritePlanGuidance([]byte(sentence+"\n"), stateDir, "s1"); err != nil {
		t.Fatalf("WritePlanGuidance: %v", err)
	}
	repo := ghrepo.MustParse("acme/widgets")
	build := func(guidance string) specs {
		return specs{stateDir: stateDir, project: "s1", prompts: composer, planGuidance: guidance, appOwners: noAppOwners,
			models:      []string{model},
			designSteps: config.DesignGateRootIssues.Steps(),
			repository: func(context.Context, string) (launchRepository, error) {
				return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
			},
			repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
				return []stepplan.PlanRole{{Name: name, Type: kind, Model: model, Prompt: "# Planted"}}, nil
			}}
	}
	builds := []struct {
		name string
		s    specs
	}{{"with", build(config.PlanGuidanceCopy(stateDir))}, {"without", build("")}}
	planted := name + " (" + kind + ")"
	for _, b := range builds {
		for _, owner := range []struct{ name, issue string }{{"the root architect", "S1-1"}, {"a sub-architect", "S1-2"}} {
			t.Run(b.name+"/"+owner.name, func(t *testing.T) {
				token, err := claim.NewToken("s1", owner.issue, claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
				spec, err := b.s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Issue: owner.issue, Tree: "S1-1", Role: claim.RoleArchitect})
				if err != nil {
					t.Fatalf("SpawnSpec: %v", err)
				}
				text, err := runtime.ComposePrompt(spec.Prompt)
				if err != nil {
					t.Fatalf("ComposePrompt: %v", err)
				}
				if held := strings.Count(text, planted); held != 1 {
					t.Errorf("the %s build's composed prompt names %q %d times, want once", b.name, planted, held)
				}
			})
		}
	}
}
