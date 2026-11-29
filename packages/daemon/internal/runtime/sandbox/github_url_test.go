package sandbox

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The deployment's GitHub base reaches each process of a pod that reaches GitHub by the route that
// hands it its other settings: an issue pod's workspace-init and a repository cache pod's process
// are given --github-url, and a role is told LEGION_GITHUB_URL beside git credential settings
// scoped to the base. A runtime with no base, or with GitHub's own URL, adds none of them: the
// init and cache argv end where they ended before the base existed, and a role's GIT_CONFIG keys
// name https://github.com.
func TestTheGitHubBaseReachesEveryProcessOfAPodThatReachesGitHub(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name, option, base string
	}{
		{name: "no base", option: "", base: ""},
		{name: "GitHub's own URL", option: "https://github.com", base: ""},
		{name: "a base", option: "http://github.com", base: "http://github.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := testOptions()
			opts.GitHubURL = tc.option
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			var flag []string
			if tc.base != "" {
				flag = []string{"--github-url", tc.base}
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
			if value, told := env[workspace.GitHubURLVar]; told != (tc.base != "") || value != tc.base {
				t.Errorf("the role is told %s=%q (told: %t), want %q told only under a base", workspace.GitHubURLVar, value, told, tc.base)
			}
			pairs := GitConfigPairs(tc.base)
			if env["GIT_CONFIG_COUNT"] != strconv.Itoa(len(pairs)) {
				t.Errorf("the role is told GIT_CONFIG_COUNT=%s, want %d", env["GIT_CONFIG_COUNT"], len(pairs))
			}
			for i, want := range map[int]string{0: workspace.GitHubCredentialKey(tc.base, "helper"), 1: workspace.GitHubCredentialKey(tc.base, "helper"), 2: workspace.GitHubCredentialKey(tc.base, "useHttpPath")} {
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

// The runtime refuses a GitHub base that is no base, naming why, and an operator's pod env that
// names LEGION_GITHUB_URL, which is the runtime's own in every pod whether or not the deployment
// sets a base: a pod env naming another base would send every git credential of the pod there.
func TestTheRuntimeRefusesABaseThatIsNoneAndAnOperatorsBase(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.GitHubURL = "https://github.com/"
	if _, err := configure(opts); err == nil || !strings.Contains(err.Error(), "the GitHub base URL ends in a slash") {
		t.Errorf("configure with a base ending in a slash = %v, want its refusal", err)
	}
	opts = testOptions()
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
