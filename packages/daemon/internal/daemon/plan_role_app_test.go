package daemon

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The boot builds the one reader of a claim's App once its store is open (run's claimApps,
// roleApps) and hands it to the runtime it builds (openSupervision, runtimeFactory), whose gh
// bundle source and walks read it (appauth.GitHubBundles, sandbox.Options.RoleApps): the App each
// role of the deployment acts as, and a role of an issue's plan read from the daemon's store, so
// one walk builds a role of the deployment's bundle once per repository, over every issue whose
// plan does not define its name (appauth.Bundles), and builds a role of a plan once for each App
// it acts as. Of the two issues read here, the first has no plan, so its plan defines no role; the
// plan of the second defines coder, of the type implementation, so coder acts there as the
// implement App, the App of its type.
func TestTheBootHandsTheRuntimeTheAppOfEachRoleOfTheDeploymentAndOfAPlan(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	// Boot reads each role's prompt file (config.ReadRolePrompt), so each role names one.
	dir := t.TempDir()
	checkerPrompt, criticPrompt := filepath.Join(dir, "checker.md"), filepath.Join(dir, "critic.md")
	writeInstructions(t, checkerPrompt, "You are the checker.\n")
	writeInstructions(t, criticPrompt, "You are the critic.\n")
	cfg.Roles = []config.Role{
		{Name: "checker", Type: "testing", PromptFile: checkerPrompt, GitHubApp: config.RoleAppImplement},
		{Name: "critic", Type: "review", PromptFile: criticPrompt, GitHubApp: config.RoleAppReview},
	}
	seen := &built{}
	startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), seen))
	seen.mu.Lock()
	apps := seen.roleApps
	seen.mu.Unlock()
	want := appauth.DeploymentApps{"checker": appauth.Implement, "critic": appauth.Review}
	if !maps.Equal(apps.Deployed, want) {
		t.Errorf("the runtime's RoleApps.Deployed = %v, want %v", apps.Deployed, want)
	}
	if apps.Plan == nil {
		t.Fatal("the runtime was handed no reader of a role of a plan")
	}
	ctx := context.Background()
	unplanned, planned := cfg.Project+"-1", cfg.Project+"-2"
	if read, err := apps.Plan(ctx, unplanned, "coder"); err != nil || read.Defines {
		t.Errorf("the runtime's reader of coder on %s, which has no plan = %+v, %v; want no role read from the store", unplanned, read, err)
	}

	putPreviousRun(t, cfg, previousRun{issues: []record.Issue{runningRoot(planned, phase.Implementing)}})
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	putPlanRole(t, st, planned, record.PlanRole{Role: "coder", Type: "implementation", Prompt: "# Coder\n\nWrite the change."})
	if app, err := apps.Of(ctx, planned, "coder"); err != nil || app != appauth.Implement {
		t.Errorf("the runtime's App of coder on %s, whose plan defines it of the type implementation = %q, %v; want %q", planned, app, err, appauth.Implement)
	}
}

// The addressing of a role an owner's plan defines names the owners the App of its type reaches,
// as it does for every role: the owners that App was read installed on that the project's live
// repositories are of and the role's container holds a directory for (plan.appOwners), for the
// App the launch's one resolution of the claim's role names (resolveClaimRole) for the claim's own
// issue. The project works acme/widgets and globex/gadgets, the implement App is installed on acme
// and globex and the review App on acme alone, so the owners show which App the role acts as:
// under tmux, whose pane holds its own App's bundle, coder, of the type implementation, is named
// acme and globex, where the review App's coder would be named acme alone; under Kubernetes the
// owners are read for both Apps of the role's pod (sandbox.PodAppRoles), so there coder is named acme.
// The role is its issue's alone, so the same name on another issue, whose plan defines no such
// role, resolves to no App and its addressing names no owner.
func TestTheAddressingOfARoleOfAPlanNamesTheOwnersItsAppReaches(t *testing.T) {
	t.Parallel()
	p := plan{repositories: newRepositories("LEGION", ghrepo.Renames{}), installed: appauth.NewInstalled(), left: appauth.NewLeftOut()}
	p.repositories.fill(ghrepo.MustParse("acme/widgets"))
	p.repositories.setLive(liveOf(t, "acme/widgets", "globex/gadgets"))
	source := appOwnersSource{installed: map[appauth.AppRole][]string{appauth.Implement: {"acme", "globex"}, appauth.Review: {"acme"}}}
	for _, app := range appauth.Roles {
		p.installed.RecordProof(app, source.installed[app])
	}
	planRole := planRoleOn("LEGION-43", record.PlanRole{Role: "coder", Type: "implementation", Prompt: "# Coder\n\nWrite the change."})
	ctx := context.Background()
	owners := map[string]map[string][]string{
		"tmux":       {"LEGION-43": {"acme", "globex"}, "LEGION-44": nil},
		"kubernetes": {"LEGION-43": {"acme"}, "LEGION-44": nil},
	}
	for _, issue := range []string{"LEGION-43", "LEGION-44"} {
		resolved, err := resolveClaimRole(ctx, planRole, nil, nil, issue, "coder")
		if err != nil {
			t.Fatalf("resolve coder on %s: %v", issue, err)
		}
		for _, runtimeName := range []string{"tmux", "kubernetes"} {
			if got, want := p.appOwners(runtimeName)(resolved.app, "coder"), owners[runtimeName][issue]; !slices.Equal(got, want) {
				t.Errorf("under %s, appOwners of coder on %s (App %q) = %q, want %q: the owners of the implement App, LEGION-43's coder's alone",
					runtimeName, issue, resolved.app, got, want)
			}
		}
	}

	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := specs{stateDir: t.TempDir(), project: "legion", prompts: composer, planRole: planRole,
		appOwners: p.appOwners("tmux"),
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		}}
	token, err := claim.NewToken("legion", "LEGION-43", "coder")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := s.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: "LEGION-43", Tree: "LEGION-42", Role: "coder"})
	if err != nil {
		t.Fatalf("the coder's spawn spec: %v", err)
	}
	if want := RepositoriesClause([]string{"acme", "globex"}); !strings.Contains(spec.Prompt.Addressing, want) {
		t.Errorf("the coder's addressing = %q, want it to hold %q", spec.Prompt.Addressing, want)
	}
}
