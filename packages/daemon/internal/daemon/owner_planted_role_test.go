package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A role file of the issue's repository defines a role whose name, type and model nothing else in
// Legion carries, of a type the deployment adds and a model it lists. The daemon composes the whole
// prompt of each launch, as the runtime starts it (runtime.ComposePrompt), and every owner's prompt,
// the root architect's and a child's architect's, holds that role's name with its type once, with
// its model in the same entry, while no prompt of Legion's other roles holds the name. The test
// compares no words of Legion's own texts: it reads only the planted marks, the `<name> (<type>)`
// form the composer writes each role in, and the `, ` and `.` that end an entry. A role of a type
// the deployment does not add, or of a model it does not list, is told to no owner, since
// register_plan refuses a plan that names it. Taking out the line of workerSpawnSpec that gives an
// owner's launch its repository's roles fails it, since no owner's prompt then names the planted
// role.
func TestEveryOwnersComposedPromptHoldsThePlantedRoleOfItsRepository(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const name, kind, model, unlisted, foreign = "zqplantedrole", "zqplantedtype", "zqplantedmodel", "zqunlistedrole", "zqforeignrole"
	repo := ghrepo.MustParse("acme/widgets")
	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer,
		types:       append(stepplan.LegionTypes(), kind),
		models:      []string{model},
		designSteps: config.DesignGateRootIssues.Steps(),
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		repositoryRoles: func(_ context.Context, read ghrepo.Repository, branch string) ([]stepplan.PlanRole, error) {
			if read != repo || branch != "main" {
				t.Errorf("the repository's roles were read of %s at %s, want acme/widgets at main", read, branch)
			}
			return []stepplan.PlanRole{{Name: name, Type: kind, Model: model, Prompt: "# Planted"}, {Name: unlisted, Type: "zqothertype", Prompt: "# Other"},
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
		for _, other := range []string{unlisted, foreign} {
			if strings.Contains(prompt, other) {
				t.Errorf("%s's composed prompt names %q, whose type the deployment does not add or whose model it does not list", owner.what, other)
			}
		}
	}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		if prompt := composed("S1-2", role); strings.Contains(prompt, name) {
			t.Errorf("the %s's composed prompt names the planted role %q; only an owner is told its repository's roles", role, name)
		}
	}
}
