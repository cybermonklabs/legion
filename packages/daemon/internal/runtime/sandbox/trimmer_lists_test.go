package sandbox

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	renderedIssueVolumePaths = 13
	newToolCache             = "legion-a-new-tools-cache"
	newMount                 = TreeRoot + "/artifacts"
	newAgentCache            = "legion-a-new-agent"
)

var (
	ompVolumeVariables = []string{
		"XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "TMPDIR", "GOCACHE", "GOMODCACHE",
		"BUN_INSTALL_CACHE_DIR", "UV_CACHE_DIR", "UV_PYTHON_INSTALL_DIR", "PUBLIC_LEAK_CHECK", "CODEGRAPH_BUILD_LOCK",
	}
	renderedVolumeVariables = map[runtime.Backend][]string{
		runtime.BackendOmp:    ompVolumeVariables,
		runtime.BackendClaude: append(slices.Clone(ompVolumeVariables), "CLAUDE_CONFIG_DIR"),
		runtime.BackendCodex:  append(slices.Clone(ompVolumeVariables), "CODEX_HOME", "LEGION_CODEX_THREAD_FILE", "LEGION_CODEX_WORK_DIR"),
		// A role on the Go harness adds nothing of its own to the issue pod's environment: the pod renders the
		// common paths, and whatever the harness's executor adds must be named here when it is added.
		runtime.BackendLegion: ompVolumeVariables,
	}
	renderedIssueVolumePathsOf = map[runtime.Backend]int{runtime.BackendOmp: 13, runtime.BackendClaude: 14, runtime.BackendCodex: 16, runtime.BackendLegion: 13}
)

func TestEveryPathTheRendererPutsOnTheIssueVolumeIsNamedByTheTrimmersLists(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1234"
	const role = claim.RoleImplementer

	protected := protectedList()
	cacheHome := roleCacheHome(t, role)
	for _, backend := range backendsRunning(t, role) {
		t.Run(string(backend), func(t *testing.T) {
			environment, mounts := issueVolumePaths(t, issue, role, backend)
			rendered := append(slices.Clone(environment), mounts...)
			if len(rendered) < renderedIssueVolumePaths {
				t.Errorf("the renderer puts %d paths on the issue's volume, want at least %d: %v. The set is read "+
					"out of the renderer, so a derivation that matched nothing would hold the trimmer's two lists to "+
					"an empty set and report agreement", len(rendered), renderedIssueVolumePaths, rendered)
			}
			wantVariables, written := renderedVolumeVariables[backend]
			if !written {
				t.Fatalf("no set of rendered volume paths is written here for the %s backend: write the variables its "+
					"launch puts on the issue's volume beside the others in renderedVolumeVariables", backend)
			}
			if want := renderedIssueVolumePathsOf[backend]; len(rendered) != want {
				t.Errorf("the renderer puts %d paths on the issue's volume for a launch on the %s backend, want exactly %d: %v",
					len(rendered), backend, want, rendered)
			}
			if got := volumeVariableNames(t, issue, role, backend, environment); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(wantVariables))) {
				t.Errorf("the renderer's values on the issue's volume for a launch on the %s backend are those of %v, want exactly %v",
					backend, got, wantVariables)
			}
			if wantMounts := []string{workspace.CloneRoot(TreeRoot), TreeRoot + "/workspaces"}; !slices.Equal(mounts, wantMounts) {
				t.Errorf("the volume's mounts and constants beside the environment are %v, want the clone root and the workspaces root %v",
					mounts, wantMounts)
			}
			base := trimmerListComplaints(protected, rendered)
			for _, complaint := range base {
				t.Error(complaint)
			}

			reportsOnly(t, "a cache the renderer added under the cache home", base,
				trimmerListComplaints(protected, append(slices.Clone(rendered), cacheHome+"/"+newToolCache)), cacheHome+"/"+newToolCache)

			for _, mount := range mounts {
				if slices.Contains(environment, mount) {
					t.Errorf("%s is already one of the renderer's environment values, so it is no evidence that the "+
						"set reaches what the environment never names", mount)
				}
			}
			reportsOnly(t, "a mount added to the volume", base,
				trimmerListComplaints(protected, append(slices.Clone(rendered), newMount)), newMount)
		})
	}

	script := renderedStartWrapper(t, role)
	installs, unprotected := cacheHomeInstalls(script, cacheHome, protected)
	if len(installs) == 0 {
		t.Errorf("the rendered start wrapper names no $XDG_CACHE_HOME path at all, though claudeCodeBlock "+
			"renders `cache=\"$XDG_CACHE_HOME/legion-claude-code\"`: the read found nothing, which is a broken "+
			"read and not agreement. Script:\n%s", script)
	}
	for _, dir := range unprotected {
		t.Errorf("the pod's install blocks render the cache %s, which ProtectedPaths does not name: the cache "+
			"home's children are reclaimable but for its exceptions, so the trimmer may delete this one under "+
			"the lock its install holds on it", dir)
	}

	_, withTheNewOne := cacheHomeInstalls(script+"\n  cache=\"$XDG_CACHE_HOME/"+newAgentCache+"\"\n", cacheHome, protected)
	if len(withTheNewOne) != len(unprotected)+1 || !slices.Contains(withTheNewOne, cacheHome+"/"+newAgentCache) {
		t.Errorf("a Legion install block rendering $XDG_CACHE_HOME/%s leaves the unprotected caches at %v, want "+
			"the one more naming %s: an install block added under the cache home and named by no list must turn "+
			"this test red", newAgentCache, withTheNewOne, cacheHome+"/"+newAgentCache)
	}
}

func issueVolumePaths(t *testing.T, issue string, role claim.Role, backend runtime.Backend) (environment, mounts []string) {
	t.Helper()
	repository, err := ghrepo.Parse("workspace repository", "owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	located, err := workspace.Location(TreeRoot, repository, issue)
	if err != nil {
		t.Fatal(err)
	}
	workspacesRoot := path.Dir(path.Dir(path.Dir(located.Dir)))
	return issueVolumeDirectories(t, issue, role, backend), []string{workspace.CloneRoot(TreeRoot), workspacesRoot}
}

func issueVolumeDirectories(t *testing.T, issue string, role claim.Role, backend runtime.Backend) []string {
	t.Helper()
	r, err := configure(volumePathOptions(backend))
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(testProject, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, role, issue)
	spec.Backend = backend
	var dirs []string
	for _, env := range r.mainEnvironment(launchOf(t, r, spec)) {
		if env.Name == "LEGION_WORKSPACE" || !strings.HasPrefix(env.Value, TreeRoot+"/") {
			continue
		}
		dirs = append(dirs, env.Value)
	}
	return dirs
}

func volumePathOptions(backend runtime.Backend) Options {
	opts := goldenOptions()
	if backend == runtime.BackendCodex {
		codexSandboxOptions(&opts)
	}
	return opts
}

func backendsRunning(t *testing.T, role claim.Role) []runtime.Backend {
	t.Helper()
	var backends []runtime.Backend
	for _, backend := range slices.Sorted(maps.Keys(runtime.Backends)) {
		if runtime.Backends[backend].Runs(role) {
			backends = append(backends, backend)
		}
	}
	if len(backends) == 0 {
		t.Fatalf("runtime.Backends declares no backend that runs %s, so there is no start environment to read", role)
	}
	return backends
}

func volumeVariableNames(t *testing.T, issue string, role claim.Role, backend runtime.Backend, values []string) []string {
	t.Helper()
	r, err := configure(volumePathOptions(backend))
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(testProject, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, role, issue)
	spec.Backend = backend
	var names []string
	for _, env := range r.mainEnvironment(launchOf(t, r, spec)) {
		if slices.Contains(values, env.Value) {
			names = append(names, env.Name)
		}
	}
	return names
}

func trimmerListComplaints(protected map[string]bool, paths []string) []string {
	var complaints []string
	for _, dir := range paths {
		reclaimable := slices.ContainsFunc(launcher.ReclaimableRoots, func(root launcher.ReclaimableRoot) bool {
			return root.Path == dir
		})
		switch {
		case reclaimable && namesPathOrAncestor(protected, dir):
			complaints = append(complaints, "the trimmer's lists both reclaim and protect "+dir+
				": its entries are swept and nothing at or under it may be deleted, so which of the two the "+
				"trimmer does is read out of the code rather than out of the lists")
		case !reclaimable && !namesPathOrAncestor(protected, dir):
			complaints = append(complaints, "neither of the trimmer's lists names "+dir+
				", though the pod renderer puts it on the issue's volume: add it to ReclaimableRoots as that "+
				"path itself, or to ProtectedPaths as that path or an ancestor of it. Sitting under a "+
				"reclaimable root is not being named by one, since only part of such a root is eligible")
		}
	}
	return complaints
}

func protectedList() map[string]bool {
	named := make(map[string]bool, len(launcher.ProtectedPaths))
	for _, p := range launcher.ProtectedPaths {
		named[p] = true
	}
	return named
}

func namesPathOrAncestor(named map[string]bool, dir string) bool {
	for p := dir; strings.HasPrefix(p, TreeRoot+"/"); p = path.Dir(p) {
		if named[p] {
			return true
		}
	}
	return false
}

var cacheHomeVariable = regexp.MustCompile(`\$\{?XDG_CACHE_HOME\}?/([A-Za-z0-9._-]+)`)

func cacheHomeInstalls(script, cacheHome string, protected map[string]bool) (rendered, unprotected []string) {
	for _, match := range cacheHomeVariable.FindAllStringSubmatch(script, -1) {
		dir := cacheHome + "/" + match[1]
		if slices.Contains(rendered, dir) {
			continue
		}
		rendered = append(rendered, dir)
		if !namesPathOrAncestor(protected, dir) {
			unprotected = append(unprotected, dir)
		}
	}
	return rendered, unprotected
}

func roleCacheHome(t *testing.T, role claim.Role) string {
	t.Helper()
	for _, env := range roleEnvironment(claim.Agent(role)) {
		if env.Name == "XDG_CACHE_HOME" {
			return env.Value
		}
	}
	t.Fatalf("roleEnvironment(%s) sets no XDG_CACHE_HOME, so the pod's install blocks have no cache home to "+
		"expand and this test has nothing to resolve them against", role)
	return ""
}

func renderedStartWrapper(t *testing.T, role claim.Role) string {
	t.Helper()
	r := sandboxRuntime(t, SandboxConfig{})
	argv := rolestart.StartArgv(launcher.RoleStateHome(string(role)), 3, testPlugins(), rolestart.ClaudeConfigDir(claim.Agent(role)),
		nil, []string{"agent"}, rolestart.InstallLockWait(r.bootTimeout, r.registrationIntervals))
	return argv[2]
}

func reportsOnly(t *testing.T, control string, base, complaints []string, added string) {
	t.Helper()
	if len(complaints) != len(base)+1 || !strings.Contains(complaints[len(complaints)-1], added) {
		t.Errorf("over the rendered set plus %s the rule reports %v, where the set alone earns %v: want the one "+
			"further complaint naming %s, since with the rule silent here the change that makes that addition to "+
			"the renderer passes", control, complaints, base, added)
	}
}
