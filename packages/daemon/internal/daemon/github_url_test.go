package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The deployment's GitHub base (github_url) reaches the runtime that starts each role, under either
// runtime, and a tmux provision: the Sandbox runtime's Options and the tmux runtime's carry it, and
// so does the request of each provision the outbox makes, GitHub's own base as much as another.
func TestTheGitHubBaseReachesEitherRuntimeAndATmuxProvision(t *testing.T) {
	t.Parallel()
	for _, base := range []workspace.GitHubBase{{}, workspace.MustParseGitHubURL("http://github.com")} {
		cfg := config.Config{Runtime: config.Runtime{Name: "tmux"}, GitHubURL: base}
		if got := tmuxOptions(cfg, "test", nil, "", "", quietLogger()).GitHubURL; got != base {
			t.Errorf("tmux GitHubURL = %s, want the deployment's %s", got.URL(), base.URL())
		}
		k := kubernetesConfig(t, "https://127.0.0.1:1")
		k.GitHubURL = base
		opts, err := sandboxOptions(k, *k.Runtime.Kubernetes, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
		if err != nil {
			t.Fatalf("sandboxOptions: %v", err)
		}
		if opts.GitHubURL != base {
			t.Errorf("Sandbox GitHubURL = %s, want the deployment's %s", opts.GitHubURL.URL(), base.URL())
		}
		var requested []workspace.GitHubBase
		r := &outbox{
			stateDir: t.TempDir(), githubURL: base, tokens: outboxTokens{}, log: quietLogger(),
			provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
				requested = append(requested, request.GitHubURL)
				return workspace.Location(request.StateDir, request.Repo, request.Issue)
			},
		}
		if err := r.provisionIn(context.Background(), "WIDGETS-7", ghrepo.MustParse("acme/widgets"), "main", false); err != nil {
			t.Fatalf("provisionIn: %v", err)
		}
		if len(requested) != 1 || requested[0] != base {
			t.Errorf("the tmux provision asked for the bases %+v, want the deployment's %s once", requested, base.URL())
		}
	}
}

// A tmux daemon's boot scopes every shared clone's helper to the deployment's GitHub base: a clone
// whose helper is current for https://github.com alone gets the base's own helper key, reset and
// then set to `legion git-credential`, and the boot logs the clone; under no base it is current and
// left as it is.
func TestTmuxBootScopesEveryClonesHelperToTheGitHubBase(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	if _, err := os.Stat(realGit); err != nil {
		t.Skipf("no git at %s: %v", realGit, err)
	}
	// As TestTmuxBootRewritesEveryOlderClonesCredentialHelper says, neither the global nor the
	// system file may reach the fix-up's git.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	cfg := config.Config{Project: "WIDGETS", StateDir: t.TempDir(), Runtime: config.Runtime{Name: "tmux"}}
	tools := map[string]string{"git": realGit}
	located, err := workspace.Location(cfg.StateDir, ghrepo.MustParse("acme/widgets"), "WIDGETS-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(located.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	fixturegit.Isolated(t, t.TempDir()).Run(located.Clone, append([]string{realGit}, fixturegit.InitWorkTree(located.Clone, "")[1:]...)...)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := reconfigureCloneCredential(context.Background(), cfg, tools, log); err != nil {
		t.Fatalf("reconfigureCloneCredential under no base: %v", err)
	}
	logs.Reset()
	if err := reconfigureCloneCredential(context.Background(), cfg, tools, log); err != nil || logs.Len() != 0 {
		t.Fatalf("reconfigureCloneCredential of a current clone under no base = %v, logged %q; want nothing done", err, logs.String())
	}

	cfg.GitHubURL = workspace.MustParseGitHubURL("http://github.com")
	if err := reconfigureCloneCredential(context.Background(), cfg, tools, log); err != nil {
		t.Fatalf("reconfigureCloneCredential under %s: %v", cfg.GitHubURL.URL(), err)
	}
	if got, want := git(t, located.Clone, "config", "--get-all", "credential.http://github.com.helper"), "\n"+workspace.GitHubCredentialHelper+"\n"; got != want {
		t.Errorf("credential.http://github.com.helper reads %q after the fix-up, want the empty reset and then %q", got, workspace.GitHubCredentialHelper)
	}
	if !strings.Contains(logs.String(), located.Clone) {
		t.Errorf("the fix-up logged %q, want a line naming %s", logs.String(), located.Clone)
	}
}

// A tmux daemon's boot brings every shared clone's origin to its repository's URL under the
// deployment's GitHub base where it names that repository's URL under the other base, beside the
// helper: a clone made under https://github.com and booted under http://github.com names
// http://github.com/acme/widgets, and booted back under GitHub's own base, where both bases'
// helper keys are already current, names https://github.com/acme/widgets again, each boot logging
// the clone. A later boot writes and logs nothing, and an origin that is no URL of the clone's
// repository under either base is left as it is.
func TestTmuxBootBringsEveryClonesOriginToTheGitHubBase(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	if _, err := os.Stat(realGit); err != nil {
		t.Skipf("no git at %s: %v", realGit, err)
	}
	// As TestTmuxBootRewritesEveryOlderClonesCredentialHelper says, neither the global nor the
	// system file may reach the fix-up's git.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	cfg := config.Config{Project: "WIDGETS", StateDir: t.TempDir(), Runtime: config.Runtime{Name: "tmux"}}
	tools := map[string]string{"git": realGit}
	repo := ghrepo.MustParse("acme/widgets")
	located, err := workspace.Location(cfg.StateDir, repo, "WIDGETS-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(located.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	fixturegit.Isolated(t, t.TempDir()).Run(located.Clone, append([]string{realGit}, fixturegit.InitWorkTree(located.Clone, "")[1:]...)...)
	git(t, located.Clone, "remote", "add", "origin", workspace.GitHubBase{}.RepositoryURL(repo))
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	boot := func(base workspace.GitHubBase) {
		t.Helper()
		logs.Reset()
		cfg.GitHubURL = base
		if err := reconfigureCloneCredential(context.Background(), cfg, tools, log); err != nil {
			t.Fatalf("reconfigureCloneCredential under %s: %v", base.URL(), err)
		}
	}
	origin := func() string { return strings.TrimSpace(git(t, located.Clone, "config", "remote.origin.url")) }
	boot(workspace.GitHubBase{})

	for _, base := range []workspace.GitHubBase{workspace.MustParseGitHubURL("http://github.com"), {}} {
		boot(base)
		if got, want := origin(), base.RepositoryURL(repo); got != want {
			t.Errorf("the clone's origin after the boot under %s is %s, want %s", base.URL(), got, want)
		}
		if !strings.Contains(logs.String(), located.Clone) {
			t.Errorf("the boot under %s logged %q, want a line naming %s", base.URL(), logs.String(), located.Clone)
		}
		before := git(t, located.Clone, "config", "--list", "--local")
		boot(base)
		if after := git(t, located.Clone, "config", "--list", "--local"); after != before || logs.Len() != 0 {
			t.Errorf("the next boot under %s rewrote the clone's config from %q to %q, logged %q; want nothing done", base.URL(), before, after, logs.String())
		}
	}

	other := "http://github.com/acme/gadgets"
	git(t, located.Clone, "config", "remote.origin.url", other)
	boot(workspace.GitHubBase{})
	if got := origin(); got != other || logs.Len() != 0 {
		t.Errorf("the boot left the origin %s as %s and logged %q, want it left as it was and nothing logged", other, got, logs.String())
	}
}
