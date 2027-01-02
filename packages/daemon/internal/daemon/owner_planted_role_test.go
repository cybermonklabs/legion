package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestEveryOwnersComposedPromptHoldsThePlantedRoleOfItsRepository(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const name, kind, model, foreign = "zqplantedrole", "zqplantedtype", "zqplantedmodel", "zqforeignrole"
	repo := ghrepo.MustParse("acme/widgets")
	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer,
		models:      []string{model},
		designSteps: config.DesignGateRootIssues.Steps(),
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		repositoryRoles: func(_ context.Context, read ghrepo.Repository, branch string) ([]stepplan.PlanRole, error) {
			if read != repo || branch != "main" {
				t.Errorf("the repository's roles were read of %s at %s, want acme/widgets at main", read, branch)
			}
			return []stepplan.PlanRole{{Name: name, Type: kind, Model: model, Prompt: "# Planted"},
				{Name: foreign, Type: kind, Model: "zqforeignmodel", Prompt: "# Foreign"}}, nil
		}}
	composed := func(issue string, role claim.Role) string {
		t.Helper()
		token, err := claim.NewToken("s1", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		spec, err := s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Issue: issue, Tree: "S1-1", Role: role})
		if err != nil {
			t.Fatalf("the %s's spawn spec on %s: %v", role, issue, err)
		}
		prompt, err := runtime.ComposePrompt(spec.Prompt)
		if err != nil {
			t.Fatalf("compose the %s's prompt on %s: %v", role, issue, err)
		}
		return prompt
	}

	planted := name + " (" + kind + ")"
	for _, owner := range []struct{ what, issue string }{{"the root architect", "S1-1"}, {"a child's architect", "S1-2"}} {
		prompt := composed(owner.issue, claim.RoleArchitect)
		if strings.Count(prompt, planted) != 1 {
			t.Errorf("%s's composed prompt names %q %d times, want once", owner.what, planted, strings.Count(prompt, planted))
		} else if entry, _, _ := strings.Cut(prompt[strings.Index(prompt, planted):], ", "); !strings.Contains(strings.SplitN(entry, ".", 2)[0], model) {
			t.Errorf("%s's composed prompt tells the planted role as %q, want its model %q in the same entry", owner.what, entry, model)
		}
		if strings.Contains(prompt, foreign) {
			t.Errorf("%s's composed prompt names %q, whose model the deployment does not list", owner.what, foreign)
		}
	}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		if prompt := composed("S1-2", role); strings.Contains(prompt, name) {
			t.Errorf("the %s's composed prompt names the planted role %q; only an owner is told its repository's roles", role, name)
		}
	}
}
