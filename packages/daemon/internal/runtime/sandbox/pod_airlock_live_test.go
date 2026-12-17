//go:build e2e

// The daemon's half of scripts/e2e/pod-airlock.sh's checks p1-p9: one role's gh files and launch
// environment, written by the daemon's own writer over leases the implement App's key mints at the
// stand-in GitHub, and laid out on the runner where the role's processes read them.

package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// podAirlockRoots are the three roots a role's own paths live under in its pod, each moved to a
// directory of LEGION_E2E_POD_AIRLOCK_OUT: the launcher's fixed root (its gh files, state and
// agent-secrets key directory), the image's home and the issue's tree (its XDG homes and TMPDIR).
var podAirlockRoots = []struct{ pod, here string }{
	{launcher.FixedRoot, "run"}, {launcher.Home, "home"}, {TreeRoot, "tree"},
}

// podAirlockInputs is what pod-airlock.sh hands the test for one role.
type podAirlockInputs struct {
	out          string
	issue        string
	repositories []ghrepo.Repository
	profile      string
	rollback     bool
	app          config.GitHubApp
	apiURL       string
	brokerURL    string
	tools        Tools
}

func readPodAirlockInputs(t *testing.T) podAirlockInputs {
	t.Helper()
	get := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s is unset: scripts/e2e/pod-airlock.sh runs this test and sets it", name)
		}
		return value
	}
	in := podAirlockInputs{
		out:       get("LEGION_E2E_POD_AIRLOCK_OUT"),
		issue:     get("LEGION_E2E_POD_AIRLOCK_ISSUE"),
		profile:   os.Getenv("LEGION_E2E_POD_AIRLOCK_PROFILE"),
		rollback:  os.Getenv("LEGION_E2E_POD_AIRLOCK_ROLLBACK") == "1",
		apiURL:    os.Getenv("LEGION_E2E_POD_AIRLOCK_GITHUB_API"),
		brokerURL: get("LEGION_E2E_POD_AIRLOCK_BROKER_URL"),
	}
	key, err := os.ReadFile(get("LEGION_E2E_POD_AIRLOCK_APP_KEY_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	in.app = config.GitHubApp{AppID: get("LEGION_E2E_POD_AIRLOCK_APP_ID"), PrivateKey: string(key)}
	for _, name := range strings.Fields(get("LEGION_E2E_POD_AIRLOCK_REPOSITORIES")) {
		repo, err := ghrepo.Parse("LEGION_E2E_POD_AIRLOCK_REPOSITORIES", name)
		if err != nil {
			t.Fatal(err)
		}
		in.repositories = append(in.repositories, repo)
	}
	in.tools = testOptions().Tools
	in.tools.Legion = get("LEGION_E2E_POD_AIRLOCK_LEGION")
	in.tools.GH = get("LEGION_E2E_POD_AIRLOCK_GH")
	in.tools.AgentSecrets = get("LEGION_E2E_POD_AIRLOCK_AGENT_SECRETS")
	for _, path := range []string{in.out, in.tools.Legion, in.tools.GH, in.tools.AgentSecrets} {
		if !filepath.IsAbs(path) {
			t.Fatalf("%s is no absolute path", path)
		}
	}
	return in
}

// options is a daemon serving the role's repositories, whose gh bundles are minted by apps, in key
// mode, as the daemon builds its own answers over its Manager (internal/daemon's sandboxRuntime),
// enrolled with the broker at brokerURL under the github_airlock switch's implement member profile
// ("" for the switch off), on the tools of the runner. The deployment runs no shared leak check,
// which the runner does not install.
func (in podAirlockInputs) options(apps *appauth.Manager, profile string) func(*Options) {
	return func(o *Options) {
		listed := func() []ghrepo.Repository { return in.repositories }
		served := servesOneOf(listed)
		installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
		o.CacheRepositories = listed
		o.Tokens = servingTokens{served: served, renames: ghrepo.Renames{}}
		o.GitHubBundles = appauth.GitHubBundles(apps, served, ghrepo.Renames{}, installed, left, appauth.RoleApps{}, claimsOfListed(listed), o.Log)
		o.ControllerCredential = appauth.ControllerCredential(apps, served, ghrepo.Renames{}, installed, left, listed, o.Log)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, listed, roles, repo)
		}
		var airlock *GitHubAirlock
		if profile != "" {
			airlock = &GitHubAirlock{Implement: profile}
		}
		o.AgentSecrets = &AgentSecrets{URL: in.brokerURL, Audience: "agent-secrets", TokenExpiry: time.Hour, GitHubAirlock: airlock}
		o.Tools = in.tools
		o.LeakCheckSetting = leakguard.Setting{}
	}
}

// local is path, a path of the role's pod, where the role's processes read it on the runner.
func (in podAirlockInputs) local(path string) string {
	for _, root := range podAirlockRoots {
		if path == root.pod || strings.HasPrefix(path, root.pod+"/") {
			return filepath.Join(in.out, root.here, strings.TrimPrefix(path, root.pod))
		}
	}
	return path
}

// TestPodAirlockProjection launches an implementer on the issue LEGION_E2E_POD_AIRLOCK_ISSUE
// working LEGION_E2E_POD_AIRLOCK_REPOSITORIES (the first its issue's own), under the switch's
// implement profile LEGION_E2E_POD_AIRLOCK_PROFILE, and then refreshes its pod's gh files, the
// daemon's writer of every slot's credential (writeSlotCredential): on the same daemon, or with
// LEGION_E2E_POD_AIRLOCK_ROLLBACK=1 on one restarted with the switch removed, which is the
// rollback. Every lease is the implement App's (LEGION_E2E_POD_AIRLOCK_APP_ID and _APP_KEY_FILE),
// minted in key mode at LEGION_E2E_POD_AIRLOCK_GITHUB_API, GitHub's own API where it is unset.
//
// Under LEGION_E2E_POD_AIRLOCK_OUT it writes each item of the implementer's gh volume where its pod
// projects it (ghItemsOf), and `env`, the variables its launch is started with (launchEnvironment),
// NUL-separated, each path of the pod moved under OUT as the files are (podAirlockRoots).
func TestPodAirlockProjection(t *testing.T) {
	t.Parallel()
	in := readPodAirlockInputs(t)
	apps := appauth.New(config.GitHubApps{Implement: in.app, Review: in.app}, appauth.Options{BaseURL: in.apiURL})
	g := newRig(t, nil, withOptions(in.options(apps, in.profile)))
	token, err := claim.NewToken(testProject, in.issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, claim.RoleImplementer, in.issue)
	spec.Repository = in.repositories[0]
	loc := g.spawn(spec)

	refresher := g.r
	if in.rollback {
		refresher = secondRuntime(t, g, in.options(apps, ""))()
	}
	refresher.refreshGitHubCredentials(g.ctx)

	pod := g.pod(loc.Sandbox.Name)
	if pod == nil {
		t.Fatalf("the launch of %s left no pod %s", token, loc.Sandbox.Name)
	}
	secret := g.secret(roleSecretName(loc.Sandbox.Name, claim.RoleImplementer))
	if secret == nil {
		t.Fatalf("the launch of %s left no Secret for its slot", token)
	}
	root := in.local(GHConfigDir)
	var owners []string
	for _, item := range ghItems(t, pod, claim.RoleImplementer) {
		data, held := secret.Data[item.Key]
		if !held {
			t.Fatalf("the implementer's gh volume projects %s, which its Secret does not hold", item.Key)
		}
		writePodAirlockFile(t, filepath.Join(root, item.Path), data)
		if owner, file := filepath.Split(item.Path); file == ghconfig.HostsFile {
			owners = append(owners, strings.TrimSuffix(owner, "/"))
			if marker, marked, err := ghconfig.AirlockOf(data); err != nil {
				t.Errorf("%s: %v", item.Path, err)
			} else if marked {
				t.Logf("%s carries the marker of %s for %s", item.Path, marker.Profile, strings.Join(marker.Targets, " "))
			} else {
				t.Logf("%s carries no marker", item.Path)
			}
		}
	}
	if len(owners) == 0 {
		t.Fatalf("the implementer's gh volume projects no owner's hosts.yml")
	}

	var env []byte
	for _, pair := range lastStart(t, g, token).Env {
		name, value, _ := strings.Cut(pair, "=")
		if name == bootTokenKey+"_FILE" {
			continue
		}
		env = append(env, name+"="+in.local(value)+"\x00"...)
	}
	writePodAirlockFile(t, filepath.Join(in.out, "env"), env)
	t.Logf("wrote %s's gh files for %s under %s, and its launch environment", token, strings.Join(slices.Sorted(slices.Values(owners)), " "), root)
}

// writePodAirlockFile writes data to path as the kubelet projects a Secret item, read-only, by a
// rename, so a keeper or a relay reading it meanwhile reads the old file or the new one whole.
func writePodAirlockFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".write-")
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(data)
	if err := file.Close(); err != nil || writeErr != nil {
		t.Fatalf("write %s: %v %v", path, writeErr, err)
	}
	if err := os.Chmod(file.Name(), 0o440); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file.Name(), path); err != nil {
		t.Fatal(err)
	}
}
