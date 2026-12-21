package daemon

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// launchSpecNamesList is the tmux runtime's committed list of the names a launch spec carries,
// read from this package's directory. internal/runtime/tmux's
// TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves reads each of its lines as a
// variable the runtime sets on a pane, a row of the guide's `runtime.tmux` table each. That
// package cannot run the builders that put the names in a spec, and this one cannot read the
// runtime's own lists, so the list is the seam between the two tests, as the table's committed
// copy is between the guide and that test.
const launchSpecNamesList = "../runtime/tmux/testdata/launch_spec_names.txt"

// The tmux runtime's list of the names a launch spec carries is every name the daemon's builders
// put in a spec and no other: `env <NAME>` for each name of a spec's Env, and `secret <NAME>` for
// each secret of its Secrets, which a pane is told behind a `<NAME>_FILE` pointer. The names are
// read by running the builders with every condition that adds one turned on: SpawnSpec for each
// of Legion's roles, for a role the deployment defines and for the controller
// (controllerSpawnSpec), with a git identity, with the stall limits in the daemon's environment
// (stallLimitVariables), and with a reviewer's host launch, its two commits, their preparation and
// the compiled git it reads with (reviewerEnvironment); a numbered GIT_CONFIG_KEY_<n> or
// GIT_CONFIG_VALUE_<n> a builder carried would be read as its class. The secrets are the launch
// secrets (launchSecrets) with each of them configured. So a
// name a builder starts carrying fails here until the list has its line, and then the tmux
// runtime's table test until the guide's table has its row; and a name no builder carries any more
// fails here until its line is out, and then that test until its row is.
func TestTheTmuxRuntimesListOfLaunchSpecNamesIsWhatTheBuildersCarry(t *testing.T) {
	// Not parallel: it sets the stall limits in the whole process's environment (t.Setenv).
	for _, name := range stallLimitVariables {
		t.Setenv(name, "1")
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	checker := config.Role{Name: "checker", Type: "testing", GitHubApp: config.RoleAppImplement}
	every := config.Config{
		Roles:                []config.Role{checker},
		EnvoyTokenFile:       "/run/legion/ENVOY_TOKEN",
		PrivateNameRulesFile: "/run/legion/private-name-rules",
		NatsNkeySeedFile:     "/run/legion/NATS_NKEY_SEED",
		GitOrigin:            workspace.GitOrigin{Base: "https://git.example.test/mirror", CAFile: "/run/legion/git-origin-ca.pem"},
	}
	secrets := map[string]string{}
	for _, name := range launchSecretNames(every, environLookup(nil)) {
		secrets[name] = "the secret's value"
	}
	repo := ghrepo.MustParse("acme/widgets")
	bot := runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}
	s := specs{
		stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners, secrets: secrets,
		roleOf: every.RoleOf, deployed: deploymentApps(every.Roles),
		gitBase:            every.GitOrigin.Base,
		slowCommandTimeout: 7 * time.Second,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return bot, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		reviewCommits: func(context.Context, string, claim.Role, claim.Token, time.Time) (string, string, error) {
			return strings.Repeat("a", 40), strings.Repeat("b", 40), nil
		},
		prepareReview: func(context.Context, string, ghrepo.Repository, string, string, string) error { return nil },
		reviewGit:     "/usr/bin/git",
	}
	claims := []supervise.Claim{{Token: claim.ControllerToken("s1"), Project: "s1", Role: claim.RoleController}}
	for _, role := range append(slices.Clone(claim.Roles), checker.Name) {
		token, err := claim.NewToken("s1", "S1-2", role)
		if err != nil {
			t.Fatal(err)
		}
		claims = append(claims, supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-1", Role: role})
	}

	carried := map[string]bool{}
	for _, c := range claims {
		spec, err := s.SpawnSpec(context.Background(), c)
		if err != nil {
			t.Fatalf("the %s's SpawnSpec: %v", c.Role, err)
		}
		wantBudget := "7s"
		if c.Role == claim.RoleController {
			wantBudget = ""
		}
		if got := spec.Env[workspace.SlowCommandTimeoutEnv]; got != wantBudget {
			t.Fatalf("the %s's working-copy timeout is %q, want %q", c.Role, got, wantBudget)
		}
		for name := range spec.Env {
			carried["env "+numberedClass(name)] = true
		}
		for name := range spec.Secrets {
			carried["secret "+name] = true
		}
	}
	listed := listedLaunchSpecNames(t)

	for _, line := range slices.Sorted(maps.Keys(carried)) {
		if !listed[line] {
			t.Errorf("a launch spec carries %s, which %s does not list: add the line, and then the row the guide's `runtime.tmux` table needs for it", line, launchSpecNamesList)
		}
	}
	for _, line := range slices.Sorted(maps.Keys(listed)) {
		if !carried[line] {
			row := strings.TrimPrefix(line, "env ")
			if name, secret := strings.CutPrefix(line, "secret "); secret {
				row = name + "_FILE"
			}
			t.Errorf("%s lists %s, which no launch spec carries: take the line out, and then the guide's `runtime.tmux` row for %s", launchSpecNamesList, line, row)
		}
	}
}

// numberedClass is name as launchSpecNamesList names it: a numbered git configuration key or
// value (GIT_CONFIG_KEY_0, GIT_CONFIG_VALUE_0, …, after runtime.GitConfigurationPrefixes) as its
// class, GIT_CONFIG_KEY_* or GIT_CONFIG_VALUE_*, and every other name as it is.
func numberedClass(name string) string {
	for _, prefix := range runtime.GitConfigurationPrefixes {
		if number, ok := strings.CutPrefix(name, prefix); ok && number != "" && strings.Trim(number, "0123456789") == "" {
			return prefix + "*"
		}
	}
	return name
}

// listedLaunchSpecNames is every line of launchSpecNamesList under its header, the run of `#`
// lines it opens with and the blank line under them.
func listedLaunchSpecNames(t *testing.T) map[string]bool {
	t.Helper()
	body, err := os.ReadFile(launchSpecNamesList)
	if err != nil {
		t.Fatalf("read %s: %v", launchSpecNamesList, err)
	}
	list := string(body)
	for strings.HasPrefix(list, "#") {
		_, list, _ = strings.Cut(list, "\n")
	}
	listed := map[string]bool{}
	for _, line := range strings.Split(list, "\n") {
		if line != "" {
			listed[line] = true
		}
	}
	if len(listed) == 0 {
		t.Fatalf("%s lists no name under its header", launchSpecNamesList)
	}
	return listed
}
