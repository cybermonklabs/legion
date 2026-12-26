package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestIssueKeepsVolumeIsFalseWhereTheNextLaunchReplacesTheVolume(t *testing.T) {
	t.Parallel()
	name := SandboxName(childToken)
	launched := func(t *testing.T) (*rig, time.Time) {
		t.Helper()
		g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
		g.spawn(childSpec(t))
		opened := g.sandbox(name).CreationTimestamp.Add(time.Second)
		if !g.r.IssueKeepsVolume(childIssue, opened) {
			t.Fatal("IssueKeepsVolume of the kept Sandbox = false before any change, want true")
		}
		return g, opened
	}
	for _, tc := range []struct {
		name string
		move func(*Options)
	}{
		{"keep_volume turned off", func(o *Options) {
			o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}
		}},
		{"issue_volume grown", func(o *Options) {
			keptVolumes(SandboxMicroVM)(o)
			o.IssueVolume = resource.MustParse("100Gi")
		}},
		{"microvm.storage_class moved", func(o *Options) {
			keptVolumes(SandboxMicroVM)(o)
			o.Sandbox.MicroVM.StorageClass = "another-microvm-class"
		}},
		{"canary_issues moved the issue to gVisor", func(o *Options) {
			keptVolumes(SandboxMicroVM, childIssue)(o)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, opened := launched(t)
			r := secondRuntime(t, g, tc.move)()
			if r.IssueKeepsVolume(childIssue, opened) {
				t.Fatalf("IssueKeepsVolume = true after %s, want false: the issue's next launch replaces the Sandbox and deletes its kept volume", tc.name)
			}
		})
	}
	t.Run("the reset mark on the Sandbox", func(t *testing.T) {
		g, opened := launched(t)
		object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
		if err != nil {
			t.Fatal(err)
		}
		marked := object.(*unstructured.Unstructured).DeepCopy()
		annotations := marked.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[volumeResetAnnotation] = initContainer + " exited 1 in pod uid-pod-failed"
		marked.SetAnnotations(annotations)
		if err := g.dyn.Tracker().Update(sandboxGVR, marked, testNamespace); err != nil {
			t.Fatal(err)
		}
		g.eventually("the Sandbox store to see the reset mark", func() bool {
			stored, err := g.r.storedSandbox(name)
			return err == nil && stored != nil && stored.Annotations[volumeResetAnnotation] != ""
		})
		if g.r.IssueKeepsVolume(childIssue, opened) {
			t.Fatal("IssueKeepsVolume = true for a Sandbox that carries the reset mark, want false: the issue's next launch resets the volume")
		}
	})
}

func TestARoundWaitsForACacheOnlyWhenTheKeptVolumeNeedsANewClone(t *testing.T) {
	t.Parallel()
	for _, corrected := range []bool{false, true} {
		name := "the replacement reuses the checkout on the kept volume"
		if corrected {
			name = "the replacement checks out a different repository"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
			spec := childSpec(t)
			old := g.spawn(spec)
			g.advance(2 * time.Second)
			if !g.r.IssueKeepsVolume(spec.Issue, *g.now.Load()) {
				t.Fatal("the original issue pod did not have a volume its next launch can keep")
			}
			if corrected {
				spec.Repository = ghrepo.MustParse("sjawhar/other-repo")
				if err := g.r.EnsureRepositoryCache(g.ctx, spec.Repository); err != nil {
					t.Fatal(err)
				}
			}
			cacheStored(g, spec.Repository)
			if status, found := g.r.RepositoryCache(spec.Repository); !found || status.Ready {
				t.Fatalf("replacement repository cache = %+v, found %t; want a cache that is not ready", status, found)
			}
			if wait := g.r.IssueRepositoryCacheWait(spec.Issue, spec.Repository); (wait != nil) != corrected {
				t.Fatalf("opening cache check = %v, repository corrected = %t", wait, corrected)
			}
			g.r.roundPodEnds = func(ctx context.Context, _ claim.Token, _ string, repo ghrepo.Repository) (bool, error) {
				return g.r.CheckIssueRepositoryCache(ctx, spec.Issue, repo) == nil, nil
			}
			got := g.resumeNext(old, &spec)
			if replaced := got.Sandbox.PodUID != old.Sandbox.PodUID; replaced == corrected {
				t.Fatalf("the launch replaced the old pod = %t, repository corrected = %t; want replacement only when it can reuse the checkout", replaced, corrected)
			}
		})
	}
}

func TestScopedCodexReplacementKeepsItsPodUntilTheDestinationCacheIsReady(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	spec.KeepIssueVolume = true
	from, to := spec.Repository, ghrepo.MustParse("sjawhar/other-repo")
	ca := gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})
	g := newRig(t, []k8sruntime.Object{ca}, withTestBootTimeout(), withOptions(func(o *Options) {
		scopedCodexOptions(o)
		o.Sandbox.Virtual = testVirtual()
		o.Sandbox.Virtual.Issues = nil
		o.Sandbox.Virtual.Repositories = []string{from.String(), to.String()}
	}))
	old := g.spawn(spec)
	first := lastStart(t, g, spec.Claim)
	g.advance(2 * time.Second)
	if s := g.sandbox(old.Sandbox.Name); s == nil || !ownsScopedVolume(s) || !g.r.IssueKeepsVolume(spec.Issue, *g.now.Load()) {
		t.Fatal("the live source pod has no retained scoped checkout")
	}
	cacheStored(g, from)
	if status, found := g.r.RepositoryCache(from); !found || status.Ready {
		t.Fatalf("source cache = %+v, found %t, want a cache that is still cloning", status, found)
	}
	if err := g.r.IssueRepositoryCacheWait(spec.Issue, from); err != nil {
		t.Fatalf("the opening gate waits for the cache of a reusable checkout: %v", err)
	}
	if err := g.r.CheckIssueRepositoryCache(g.ctx, spec.Issue, from); err != nil {
		t.Fatalf("the live gate waits for the cache of a reusable checkout: %v", err)
	}

	sibling := scopedIssueSpec(t, "LEGION-210", claim.RoleArchitect)
	sibling.Repository = to
	siblingLoc := g.spawn(sibling)
	if virtual, err := g.r.VirtualWorkspaceOf(siblingLoc); err != nil || !virtual {
		t.Fatalf("the ordinary sibling in the destination repository should be virtual, virtual=%t err=%v", virtual, err)
	}
	if err := g.r.IssueRepositoryCacheWait(sibling.Issue, to); err != nil {
		t.Fatalf("the virtual sibling waits for an unused checkout cache: %v", err)
	}
	if err := g.r.CheckIssueRepositoryCache(g.ctx, sibling.Issue, to); err != nil {
		t.Fatalf("the virtual sibling's live gate checks an unused checkout cache: %v", err)
	}
	if err := g.r.IssueRepositoryCacheWait(spec.Issue, to); err == nil || !strings.Contains(err.Error(), to.String()) {
		t.Errorf("opening preflight for the selected issue's repository correction %s -> %s = %v, want a wait naming the missing destination cache", from, to, err)
	}

	if err := g.r.EnsureRepositoryCache(g.ctx, to); err != nil {
		t.Fatal(err)
	}
	cacheStored(g, to)
	cache := CacheSandboxName(testProject, to)
	g.editPod(cache, "the destination cache pod reports ready", readyCacheSince(*g.now.Load()))
	service, err := g.kube.Tracker().Get(servicesGVR, testNamespace, cache)
	if err != nil {
		t.Fatal(err)
	}
	good := service.(*corev1.Service).DeepCopy()
	broken := good.DeepCopy()
	broken.OwnerReferences = nil
	if err := g.kube.Tracker().Update(servicesGVR, broken, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the destination cache is refused because its Service lost its owner", func() bool {
		status, found := g.r.RepositoryCache(to)
		return found && status.State == cacheRefused && strings.Contains(status.Reason, "has no controller")
	})

	var checked ghrepo.Repository
	var refused error
	g.r.roundPodEnds = func(ctx context.Context, _ claim.Token, _ string, repo ghrepo.Repository) (bool, error) {
		checked = repo
		refused = g.r.CheckIssueRepositoryCache(ctx, spec.Issue, repo)
		return refused == nil, nil
	}
	spec.Repository = to
	spec = nextGeneration(spec, 2)
	spec.ResumeSessionFile = resumeSession
	g.clearActions()
	_, err = g.r.Resume(g.ctx, &old, spec)
	if checked != to || refused == nil || !strings.Contains(refused.Error(), "has no controller") {
		t.Errorf("live preflight checked %s and refused with %v, want the destination cache's broken Service", checked, refused)
	}
	if pod := g.pod(old.Sandbox.Name); pod == nil || string(pod.UID) != old.Sandbox.PodUID || pod.DeletionTimestamp != nil {
		t.Fatalf("Resume suspended the original pod %s before its destination cache was ready: %v", old.Sandbox.PodUID, err)
	}
	var awaiting *runtime.AwaitingPodRound
	if !errors.As(err, &awaiting) || awaiting.Pod.Sandbox == nil || awaiting.Pod.Sandbox.PodUID != old.Sandbox.PodUID {
		t.Fatalf("Resume with the broken destination cache = %v, want a wait tied to the original pod %s", err, old.Sandbox.PodUID)
	}
	if start := lastStart(t, g, spec.Claim); start.Generation != first.Generation {
		t.Fatalf("Resume sent a Start for generation %d before the destination cache was ready", start.Generation)
	}
	expectSteps(t, steps(t, g.writes(), old.Sandbox.Name))

	if err := g.kube.Tracker().Update(servicesGVR, good, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the corrected repository cache to be ready with its repaired Service", func() bool {
		status, found := g.r.RepositoryCache(to)
		return found && status.Ready
	})
	fresh, err := g.r.Resume(g.ctx, &old, spec)
	if err != nil || fresh.Sandbox == nil {
		t.Fatalf("Resume after the destination cache became ready = %+v, %v, want a replacement pod", fresh, err)
	}
	if fresh.Sandbox.PodUID == old.Sandbox.PodUID {
		t.Fatalf("the relaunch kept the old pod %s after the destination cache became ready", old.Sandbox.PodUID)
	}
	pod := g.pod(fresh.Sandbox.Name)
	if pod == nil || string(pod.UID) != fresh.Sandbox.PodUID {
		t.Fatalf("the corrected launch returned pod %s, but that pod is absent", fresh.Sandbox.PodUID)
	}
	if repo, ok := fetchRepository(pod); !ok || repo != to {
		t.Fatalf("replacement checkout repository = %s, named %t, want %s", repo, ok, to)
	}
}

func TestScopedCodexResumeUsesThePhysicalCheckoutForRepositoryAliases(t *testing.T) {
	t.Parallel()
	from := ghrepo.MustParse("sjawhar/legion-smoke")
	renamed := ghrepo.MustParse("sjawhar/legion-renamed")
	for _, tc := range []struct {
		name    string
		to      ghrepo.Repository
		renames ghrepo.Renames
	}{
		{name: "case_only", to: ghrepo.MustParse("sjawhar/LEGION-Smoke")},
		{name: "configured_rename", to: renamed, renames: ghrepo.MustRenames(ghrepo.MustRename(from.String(), renamed.String()))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(func(o *Options) {
				scopedCodexOptions(o)
				o.RepositoryRenames = tc.renames
			}))
			spec := scopedIssueSpec(t, testTree, claim.RoleImplementer)
			spec.Repository, spec.Backend, spec.KeepIssueVolume = from, runtime.BackendCodex, true
			old := g.spawn(spec)
			first := lastStart(t, g, spec.Claim)
			if err := g.r.Release(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &old}); err != nil {
				t.Fatal(err)
			}
			var checked ghrepo.Repository
			g.r.roundPodEnds = func(_ context.Context, _ claim.Token, _ string, repo ghrepo.Repository) (bool, error) {
				checked = repo
				return false, nil
			}
			spec = nextGeneration(spec, 2)
			spec.Repository = tc.to
			spec.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
			spec.ResumeSessionFile = filepath.Join("/legion/scratch/state/implementer/codex", string(spec.Claim), "1/sessions/rollout-2026-01-01T12-00-00-"+spec.ResumeSessionID+".jsonl")
			g.clearActions()
			resumed, err := g.r.Resume(g.ctx, &old, spec)
			if checked != tc.to {
				t.Fatalf("the update round read repository %s, want the prepared repository %s", checked, tc.to)
			}
			if err != nil || resumed.Sandbox == nil || resumed.Sandbox.PodUID != old.Sandbox.PodUID {
				t.Fatalf("Resume for repository alias %s -> %s = %+v, %v, want a Start in original pod %s", from, tc.to, resumed, err, old.Sandbox.PodUID)
			}
			if changes := steps(t, g.writes(), old.Sandbox.Name); slices.Contains(changes, "suspend") {
				t.Fatalf("the repository alias suspended its retained pod: %v", changes)
			}
			start := lastStart(t, g, spec.Claim)
			if start.Generation != spec.Generation {
				t.Fatalf("the last Start is for generation %d, want the resumed generation %d", start.Generation, spec.Generation)
			}
			want, err := WorkspaceDir(from, spec.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if got := startEnv(start)["LEGION_WORKSPACE"]; got != want {
				t.Errorf("the alias launch workspace = %q, want the pod's original checkout %q", got, want)
			}
			if got, want := codexWritableRoots(t, start.Argv), codexWritableRoots(t, first.Argv); got != want {
				t.Errorf("the alias launch's Codex writable roots = %q, want the original checkout's roots %q", got, want)
			}
			if got, err := g.r.PodRepository(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &resumed}); err != nil || got != from.String() {
				t.Errorf("the retained pod's repository = %q, %v, want the physical checkout of %s", got, err, from)
			}
		})
	}
}

func TestScopedCodexRoleInitEntersAnExistingNativeCheckout(t *testing.T) {
	t.Parallel()
	probe := newKeptRoleInitProbe(t)
	const native = "/legion/workspaces/acme/widgets/legion-208"
	probe.checkout(native)
	if output, status, err := probe.run(1, native); err != nil || status != "0" || !strings.Contains(output, probe.wantOutput(native)) {
		t.Fatalf("the existing checkout did not run its shim in the role namespace: status %q, %v\n%s", status, err, output)
	}
}

func TestScopedCodexResumeEntersTheRetainedCheckoutWhileTheDestinationCacheIsCold(t *testing.T) {
	t.Parallel()
	probe := newKeptRoleInitProbe(t)
	spec := scopedIssueSpec(t, testTree, claim.RoleImplementer)
	spec.Backend, spec.KeepIssueVolume = runtime.BackendCodex, true
	from, to := spec.Repository, ghrepo.MustParse("sjawhar/other-repo")
	g := newRig(t, nil, withOptions(func(o *Options) {
		scopedCodexOptions(o)
		o.Sandbox.Virtual = testVirtual()
		o.Sandbox.Virtual.Issues = nil
		o.Sandbox.Virtual.Repositories = []string{from.String(), to.String()}
	}))
	old := g.spawn(spec)
	oldName := old.Sandbox.Name
	original := g.pod(oldName)
	if original == nil {
		t.Fatal("the first Codex launch has no pod")
	}
	disk := scopedIssueDisk(t, original)
	if disk.PersistentVolumeClaim == nil || disk.PersistentVolumeClaim.ClaimName != IssueClaimName(spec.Claim) {
		t.Fatalf("the first Codex launch did not mount its retained volume: %+v", disk)
	}
	first := lastStart(t, g, spec.Claim)

	a, err := WorkspaceDir(from, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	b, err := WorkspaceDir(to, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	probe.checkout(a)
	if _, err := os.Stat(probe.workspaceOnVolume(b)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the destination checkout exists or could not be checked: %v", err)
	}
	wantOutput := probe.wantOutput(a)
	if output, status, err := probe.run(first.Generation, startEnv(first)["LEGION_WORKSPACE"]); err != nil || status != "0" || !strings.Contains(output, wantOutput) {
		t.Fatalf("the original launch did not enter repository %s in its role namespace: status %q, %v\n%s", from, status, err, output)
	}
	output, status, err := probe.run(first.Generation, b)
	var initFailure *exec.ExitError
	missing := probe.workspaceOnVolume(b)
	wantMissing := "role-init: start the role in " + missing + ": chdir " + missing + ": no such file or directory"
	if !errors.As(err, &initFailure) || initFailure.ExitCode() != launcher.RoleInitSetupFailedExit ||
		status != "" || !strings.Contains(output, wantMissing) {
		t.Fatalf("the missing-checkout control did not fail at role-init's directory change: status %q, %v\n%s", status, err, output)
	}

	if err := g.r.Release(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &old}); err != nil {
		t.Fatalf("stop the original role before resuming it: %v", err)
	}
	var checked ghrepo.Repository
	var wait error
	g.r.roundPodEnds = func(ctx context.Context, _ claim.Token, _ string, repo ghrepo.Repository) (bool, error) {
		checked = repo
		wait = g.r.CheckIssueRepositoryCache(ctx, spec.Issue, repo)
		return wait == nil, nil
	}
	spec = nextGeneration(spec, 2)
	spec.Repository = to
	spec.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	spec.ResumeSessionFile = filepath.Join("/legion/scratch/state/implementer/codex", string(spec.Claim), "1/sessions/rollout-2026-01-01T12-00-00-"+spec.ResumeSessionID+".jsonl")
	g.clearActions()
	resumed, err := g.r.Resume(g.ctx, &old, spec)
	if checked != to || wait == nil || !strings.Contains(wait.Error(), to.String()) {
		t.Fatalf("the update preflight checked %s and returned %v, want it to wait for the cold cache of %s", checked, wait, to)
	}
	if changes := steps(t, g.writes(), oldName); slices.Contains(changes, "suspend") {
		t.Fatalf("resume suspended the original pod before %s was ready: %v", to, changes)
	}
	if pod := g.pod(oldName); pod == nil || string(pod.UID) != old.Sandbox.PodUID || pod.DeletionTimestamp != nil {
		t.Fatalf("resume removed or displaced the pod of %s before %s was ready", from, to)
	}
	start := lastStart(t, g, spec.Claim)
	var awaiting *runtime.AwaitingPodRound
	if errors.As(err, &awaiting) {
		if awaiting.Pod.Sandbox == nil || awaiting.Pod.Sandbox.PodUID != old.Sandbox.PodUID || start.Generation != first.Generation {
			t.Fatalf("the resume reported a wait %+v, but sent generation %d or named another pod", awaiting, start.Generation)
		}
		return
	}
	if err != nil || resumed.Sandbox == nil || resumed.Sandbox.PodUID != old.Sandbox.PodUID || start.Generation != spec.Generation {
		t.Fatalf("resume = %+v, %v, launcher generation %d, want generation %d in the retained pod", resumed, err, start.Generation, spec.Generation)
	}
	if repo, err := g.r.PodRepository(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &resumed}); err != nil || repo != from.String() {
		t.Fatalf("the resumed process's retained pod records repository %q, %v, want %s", repo, err, from)
	}
	if output, status, err := probe.run(start.Generation, startEnv(start)["LEGION_WORKSPACE"]); err != nil || status != "0" || !strings.Contains(output, wantOutput) {
		t.Fatalf("the resumed Codex role could not enter retained repository %s while %s waits for its cache: status %q, %v\n%s", from, to, status, err, output)
	}
	if got, want := codexWritableRoots(t, start.Argv), codexWritableRoots(t, first.Argv); got != want {
		t.Fatalf("the resumed role's Codex writable roots = %q, want the original checkout's roots %q", got, want)
	}
}

func codexWritableRoots(t *testing.T, argv []string) string {
	t.Helper()
	for _, arg := range argv {
		_, section, found := strings.Cut(arg, "[permissions.legion_worker.workspace_roots]\n")
		if !found {
			continue
		}
		if roots, _, complete := strings.Cut(section, "[shell_environment_policy]\n"); complete && roots != "" {
			return roots
		}
	}
	t.Fatal("the Codex launch has no writable workspace roots")
	return ""
}

const (
	retainedRoleInitOptIn = "LEGION_TEST_RETAINED_ROLE_INIT"
	retainedRoleWork     = "the work retained in the first checkout"
)

type keptRoleInitProbe struct {
	t                        *testing.T
	scratch, unshare, legion string
	cover                    launcher.RoleCover
}

func newKeptRoleInitProbe(t *testing.T) *keptRoleInitProbe {
	t.Helper()
	if os.Getenv(retainedRoleInitOptIn) != "1" {
		if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
			t.Fatalf("sandbox_retained_role_init_test must set %s=1", retainedRoleInitOptIn)
		}
		t.Skipf("the role-init test requires an unprivileged namespace runner and %s=1", retainedRoleInitOptIn)
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Fatalf("the role-init test requires util-linux unshare: %v", err)
	}
	scratch := keptRoleInitScratch(t)
	cover, err := launcher.LayOutRole(filepath.Join(scratch, "launcher"), string(claim.RoleImplementer))
	if err != nil {
		t.Fatal(err)
	}
	return &keptRoleInitProbe{t: t, scratch: scratch, unshare: unshare, legion: buildLegion(t), cover: cover}
}

func (p *keptRoleInitProbe) workspaceOnVolume(podPath string) string {
	p.t.Helper()
	relative, ok := strings.CutPrefix(podPath, TreeRoot+"/")
	if !ok {
		p.t.Fatalf("native workspace %q is outside the issue volume mounted at %s", podPath, TreeRoot)
	}
	return filepath.Join(p.scratch, "issue-volume", relative)
}

func (p *keptRoleInitProbe) checkout(workspace string) {
	p.t.Helper()
	dir := p.workspaceOnVolume(workspace)
	writeFile(p.t, filepath.Join(dir, "retained-work"), retainedRoleWork+"\n")
	fixturegit.Isolated(p.t, filepath.Join(p.scratch, "git-home")).Run(dir, "git", "init", "--quiet")
}

func (p *keptRoleInitProbe) wantOutput(workspace string) string {
	p.t.Helper()
	return "workspace=" + p.workspaceOnVolume(workspace) + "\nrole-uid=1000\n" + retainedRoleWork + "\n"
}

func (p *keptRoleInitProbe) run(generation uint64, workspace string) (string, string, error) {
	p.t.Helper()
	const inspect = `printf 'workspace=%s\n' "$(pwd -P)"
read -r uid _ </proc/self/uid_map
printf 'role-uid=%s\n' "$uid"
cat retained-work`
	ctx, cancel := context.WithTimeout(p.t.Context(), 15*time.Second)
	defer cancel()
	status, err := os.CreateTemp(p.scratch, "role-status-")
	if err != nil {
		p.t.Fatal(err)
	}
	defer status.Close()
	argv, err := launcher.RoleInitArgv(launcher.RoleInitConfig{
		RoleCover: p.cover, Role: string(claim.RoleImplementer), Generation: generation, StatusFD: 3, MicroVM: true,
		Argv: []string{"/bin/sh", "-ec", inspect},
	})
	if err != nil {
		p.t.Fatal(err)
	}
	argv[0] = p.legion
	args := append([]string{"--user", "--map-root-user", "--mount", "--ipc", "--"}, argv...)
	cmd := exec.CommandContext(ctx, p.unshare, args...)
	cmd.ExtraFiles = []*os.File{status}
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + p.cover.Home, "LEGION_WORKSPACE=" + p.workspaceOnVolume(workspace)}
	output, runErr := cmd.CombinedOutput()
	word, err := os.ReadFile(status.Name())
	if err != nil {
		p.t.Fatal(err)
	}
	return string(output), strings.TrimSpace(string(word)), runErr
}

func keptRoleInitScratch(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if !strings.HasPrefix(dir, "/tmp/") && !strings.HasPrefix(dir, "/var/tmp/") {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err = os.MkdirTemp(home, "legion-kept-role-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
