package sandbox

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The deployment's GitHub base reaches each process of a pod that reaches GitHub by the route that
// hands it its other settings: an issue pod's workspace-init and a repository cache pod's process
// are given --github-url, and a role is told LEGION_GITHUB_URL beside git credential settings
// scoped to the base. A runtime under GitHub's own base adds none of them, and a role's GIT_CONFIG
// keys name https://github.com.
func TestTheGitHubBaseReachesEveryProcessOfAPodThatReachesGitHub(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name string
		base workspace.GitHubBase
		told string
	}{
		{name: "no base", base: workspace.GitHubBase{}, told: ""},
		{name: "a base", base: workspace.HTTPGitHub, told: "http://github.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := testOptions()
			opts.GitHubURL = tc.base
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			var flag []string
			if tc.told != "" {
				flag = []string{workspace.GitHubURLFlag, tc.told}
			}

			init := containerNamed(t, podOf(t, r, workerSpec(t)), initContainer)
			wantInit := slices.Concat([]string{r.tools.Legion, "workspace-init", "provision", "--issue", workerSpec(t).Issue,
				"--repo", workerSpec(t).Repository.String(), "--default-branch", workerSpec(t).DefaultBranch, "--root", TreeRoot,
				"--credential-helper", workspace.GitHubCredentialHelper}, flag)
			if !slices.Equal(init.Command, wantInit) {
				t.Errorf("workspace-init runs %q, want %q", init.Command, wantInit)
			}

			cache := r.cachePodTemplate(CacheSandboxName(r.project, repo), repo).Spec.Containers[0]
			wantCache := slices.Concat([]string{r.tools.Legion, "workspace-init", "cache", "--repo", repo.String(), "--root", CacheRoot,
				"--listen", ":8418", "--refresh", r.cacheConfig.Refresh.String()}, flag)
			if !slices.Equal(cache.Command, wantCache) {
				t.Errorf("the cache pod runs %q, want %q", cache.Command, wantCache)
			}

			env := envOf(workerOf(t, r, workerSpec(t)))
			if value, told := env[workspace.GitHubURLVar]; told != (tc.told != "") || value != tc.told {
				t.Errorf("the role is told %s=%q (told: %t), want %q told only under a base", workspace.GitHubURLVar, value, told, tc.told)
			}
			pairs := GitConfigPairs(tc.base)
			if env["GIT_CONFIG_COUNT"] != strconv.Itoa(len(pairs)) {
				t.Errorf("the role is told GIT_CONFIG_COUNT=%s, want %d", env["GIT_CONFIG_COUNT"], len(pairs))
			}
			for i, want := range map[int]string{0: tc.base.CredentialKey("helper"), 1: tc.base.CredentialKey("helper"), 2: tc.base.CredentialKey("useHttpPath")} {
				if got := env["GIT_CONFIG_KEY_"+strconv.Itoa(i)]; got != want {
					t.Errorf("the role is told GIT_CONFIG_KEY_%d=%q, want %q", i, got, want)
				}
			}
			for i, pair := range pairs {
				if env["GIT_CONFIG_KEY_"+strconv.Itoa(i)] != pair[0] || env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] != pair[1] {
					t.Errorf("the role's GIT_CONFIG pair %d is %q=%q, want %q", i, env["GIT_CONFIG_KEY_"+strconv.Itoa(i)], env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)], pair)
				}
			}
		})
	}
}

// The runtime refuses an operator's pod env that names LEGION_GITHUB_URL, which is the runtime's
// own in every pod whether or not the deployment sets a base: a pod env naming another base would
// send every git credential of the pod there.
func TestTheRuntimeRefusesAnOperatorsBase(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.Pod.Env = maps.Clone(opts.Pod.Env)
	if opts.Pod.Env == nil {
		opts.Pod.Env = map[string]string{}
	}
	opts.Pod.Env[workspace.GitHubURLVar] = "http://github.com"
	if _, err := configure(opts); err == nil || !strings.Contains(err.Error(), workspace.GitHubURLVar) {
		t.Errorf("configure with an operator's %s = %v, want a refusal naming it", workspace.GitHubURLVar, err)
	}
	if !runtimeOwned[workspace.GitHubURLVar] {
		t.Errorf("runtimeOwned holds no %s, so a spec could point a role at another base", workspace.GitHubURLVar)
	}
}

// A pod's shape records the GitHub base the pod was made under, its URL where it is not GitHub's
// own and nothing for GitHub's own (whose encoding the manifest goldens hold byte for byte), and a
// daemon restarted under the other base reads the pod as drifted on the base alone, a kind that
// drains. A role started in that kept pod is told the base its pod was made under, the one its
// clones name, in both directions: its LEGION_GITHUB_URL and its git credential settings.
func TestAKeptPodsRoleIsToldTheGitHubBaseThePodWasMadeUnder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		made, now workspace.GitHubBase
	}{
		{name: "made under http://github.com, restarted under GitHub's own", made: workspace.HTTPGitHub},
		{name: "made under GitHub's own, restarted under http://github.com", now: workspace.HTTPGitHub},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(func(o *Options) { o.GitHubURL = tc.made }))
			loc := g.spawn(workerSpec(t))
			if recorded := recordedGitHubBase(g.sandbox(loc.Sandbox.Name), tc.now); recorded != tc.made {
				t.Fatalf("the pod's shape records the base %s, want %s, the one it was made under", recorded.URL(), tc.made.URL())
			}
			r2 := restartedOver(t, g, loc, func(o *Options) { o.GitHubURL = tc.now })
			if kinds := driftReasonsOf(t, g, r2, loc).Kinds(); !slices.Equal(kinds, []runtime.DriftKind{runtime.DriftGitHubBase}) {
				t.Fatalf("PodDrift names the kinds %v, want the GitHub base alone", kinds)
			}
			if kept := resumeTester(t, g, r2, loc); kept.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("Resume replaced the pod %s with %s; the GitHub base drains, so the launch keeps it", loc.Sandbox.PodUID, kept.Sandbox.PodUID)
			}
			env := startEnv(startSent(t, g, 2))
			if value, told := env[workspace.GitHubURLVar]; told != !tc.made.IsZero() || (told && value != tc.made.URL()) {
				t.Errorf("the role started in the kept pod is told %s=%q (told: %t), want the pod's base %s", workspace.GitHubURLVar, value, told, tc.made.URL())
			}
			pairs := GitConfigPairs(tc.made)
			if env["GIT_CONFIG_COUNT"] != strconv.Itoa(len(pairs)) {
				t.Errorf("the role started in the kept pod is told GIT_CONFIG_COUNT=%s, want %d, the pairs of the pod's base", env["GIT_CONFIG_COUNT"], len(pairs))
			}
			for i, pair := range pairs {
				if env["GIT_CONFIG_KEY_"+strconv.Itoa(i)] != pair[0] || env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] != pair[1] {
					t.Errorf("the role's GIT_CONFIG pair %d is %q=%q, want %q, the pod's base's", i, env["GIT_CONFIG_KEY_"+strconv.Itoa(i)], env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)], pair)
				}
			}
		})
	}
}
