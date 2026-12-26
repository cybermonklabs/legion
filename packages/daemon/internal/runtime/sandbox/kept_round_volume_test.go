package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
	kept, err := g.r.Resume(g.ctx, &old, spec)
	if checked != to || refused == nil || !strings.Contains(refused.Error(), "has no controller") {
		t.Errorf("live preflight checked %s and refused with %v, want the destination cache's broken Service", checked, refused)
	}
	if pod := g.pod(old.Sandbox.Name); pod == nil || string(pod.UID) != old.Sandbox.PodUID || pod.DeletionTimestamp != nil {
		t.Fatalf("Resume suspended the original pod %s before its destination cache was ready (returned %+v, %v)", old.Sandbox.PodUID, kept, err)
	}
	if err != nil || kept.Sandbox == nil || kept.Sandbox.PodUID != old.Sandbox.PodUID {
		t.Fatalf("Resume with the broken destination cache = %+v, %v, want original pod %s", kept, err, old.Sandbox.PodUID)
	}
	expectSteps(t, steps(t, g.writes(), old.Sandbox.Name), "record addresses")

	if err := g.kube.Tracker().Update(servicesGVR, good, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the corrected repository cache to be ready with its repaired Service", func() bool {
		status, found := g.r.RepositoryCache(to)
		return found && status.Ready
	})
	fresh := g.resumeNext(kept, &spec)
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
