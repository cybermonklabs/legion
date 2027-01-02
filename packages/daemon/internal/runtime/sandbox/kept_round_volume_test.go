package sandbox

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

	good := prepareScopedReplacementCache(t, g, to, false)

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
	_, err := g.r.Resume(g.ctx, &old, spec)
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

func TestScopedCodexMovedStreamWaitsForTheDestinationCacheBeforeDisplacement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ready bool
	}{
		{"broken_service", false},
		{"ready_service", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := scopedIssueSpec(t, testTree, claim.RoleImplementer)
			spec.Backend, spec.KeepIssueVolume = runtime.BackendCodex, true
			from, to := spec.Repository, ghrepo.MustParse("sjawhar/other-repo")
			placement := func(o *Options) {
				scopedCodexOptions(o)
				o.Sandbox.Virtual = testVirtual()
				o.Sandbox.Virtual.Issues = nil
				o.Sandbox.Virtual.Repositories = []string{from.String(), to.String()}
			}
			ca := gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})
			g := newRig(t, []k8sruntime.Object{ca}, withTestBootTimeout(), withOptions(placement))
			old := g.spawn(spec)
			g.advance(2 * time.Second)
			name := old.Sandbox.Name
			before := g.sandbox(name)
			if before == nil || !ownsScopedVolume(before) {
				t.Fatal("the live Codex pod did not start with a scoped retained volume")
			}
			g.eventually("the original pod's launcher to report the accepted Start", func() bool {
				state, connected := g.r.launchers.State(spec.Claim, old.Sandbox.PodUID)
				return connected && state.Child != nil && state.Child.Generation == old.Sandbox.Generation
			})
			claimName := IssueClaimName(spec.Claim)
			pvc := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: claimName, Namespace: testNamespace, UID: "retained-scoped-pvc"},
				Spec:       *before.Spec.VolumeClaimTemplates[0].Spec.DeepCopy(),
				Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
			}
			pvc.Spec.VolumeName = "retained-scoped-disk"
			claims := g.kube.CoreV1().PersistentVolumeClaims(testNamespace)
			if _, err := claims.Create(g.ctx, pvc, metav1.CreateOptions{}); err != nil {
				t.Fatalf("record the scoped pod's bound PVC in the fixture: %v", err)
			}
			wantRetainedPod := func(uid string) *corev1.Pod {
				t.Helper()
				current := g.sandbox(name)
				if current == nil || current.UID != before.UID || !ownsScopedVolume(current) ||
					!slices.EqualFunc(current.Spec.VolumeClaimTemplates, before.Spec.VolumeClaimTemplates, sameClaimTemplate) {
					t.Fatalf("the scoped Sandbox no longer holds the original retained volume (original Sandbox UID %s)", before.UID)
				}
				retainedClaim, err := claims.Get(g.ctx, claimName, metav1.GetOptions{})
				if err != nil || retainedClaim.UID != pvc.UID || retainedClaim.Spec.VolumeName != pvc.Spec.VolumeName || retainedClaim.Status.Phase != corev1.ClaimBound {
					t.Fatalf("the original PVC %s is no longer bound to %s: %+v, %v", pvc.UID, pvc.Spec.VolumeName, retainedClaim, err)
				}
				pod := g.pod(name)
				if pod == nil || string(pod.UID) != uid || pod.DeletionTimestamp != nil {
					t.Fatalf("the scoped Sandbox has no live pod %s", uid)
				}
				if disk := scopedIssueDisk(t, pod); disk.PersistentVolumeClaim == nil || disk.PersistentVolumeClaim.ClaimName != claimName {
					t.Fatalf("pod %s does not mount the original PVC %s: %+v", uid, claimName, disk)
				}
				return pod
			}
			if repo, named := fetchRepository(wantRetainedPod(old.Sandbox.PodUID)); !named || repo != from {
				t.Fatalf("the original pod names repository %s (named=%t), want %s", repo, named, from)
			}
			prepareScopedReplacementCache(t, g, to, tc.ready)

			var planned, displaced tookLaunches
			var roundChecks []ghrepo.Repository
			restarted := secondRuntime(t, g, func(o *Options) {
				placement(o)
				moveStream(o)
				o.LaunchTakes = func(ctx context.Context, take runtime.TakenPod) error {
					planned.record(ctx, take)
					return nil
				}
				o.LaunchTook = displaced.record
				o.RoundPodEnds = func(_ context.Context, _ claim.Token, _ string, repo ghrepo.Repository) (bool, error) {
					roundChecks = append(roundChecks, repo)
					return false, nil
				}
			})()
			wantMoved := movedAddress{connectFlag, g.opts.StreamURL, movedStreamURL}
			if obs, err := restarted.Probe(g.ctx, old); err != nil || obs.Kind != runtime.StaleAddress || !strings.Contains(obs.Detail, wantMoved.String()) {
				t.Fatalf("the original role does not have the expected moved stream: %+v, %v, want %s", obs, err, wantMoved)
			}
			if _, connected := restarted.launchers.State(spec.Claim, old.Sandbox.PodUID); connected {
				t.Fatal("the old launcher unexpectedly reached the restarted runtime's changed stream")
			}
			cacheErr := restarted.CheckIssueRepositoryCache(g.ctx, spec.Issue, to)
			if tc.ready && cacheErr != nil || !tc.ready && (cacheErr == nil ||
				!strings.Contains(cacheErr.Error(), to.String()) || !strings.Contains(cacheErr.Error(), "has no controller")) {
				t.Fatalf("the destination cache preflight (ready=%t) = %v", tc.ready, cacheErr)
			}

			spec = nextGeneration(spec, 2)
			spec.Repository = to
			spec.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
			spec.ResumeSessionFile = filepath.Join("/legion/scratch/state/implementer/codex", string(spec.Claim), "1/sessions/rollout-2026-01-01T12-00-00-"+spec.ResumeSessionID+".jsonl")
			g.clearActions()
			next, err := restarted.Resume(g.ctx, &old, spec)
			writes := g.writes()
			starts := func(frame shimwire.Frame) bool {
				start, ok := frame.(shimwire.LauncherStart)
				return ok && start.Generation == spec.Generation
			}
			if !tc.ready {
				var awaiting *runtime.AwaitingPodRound
				if !errors.As(err, &awaiting) || awaiting.Pod.Sandbox == nil || awaiting.Pod.Sandbox.PodUID != old.Sandbox.PodUID {
					t.Errorf("Resume with the moved stream and broken destination Service = %+v, %v, want a typed wait on pod %s", next, err, old.Sandbox.PodUID)
				}
				if len(writes) != 0 || len(planned.all()) != 0 || len(displaced.all()) != 0 || slices.ContainsFunc(g.sent(spec.Claim), starts) {
					t.Errorf("Resume before %s's cache was ready wrote %v, recorded displacements %v/%v, and sent new Start=%t (round checks %v)",
						to, writes, planned.all(), displaced.all(), slices.ContainsFunc(g.sent(spec.Claim), starts), roundChecks)
				}
				wantRetainedPod(old.Sandbox.PodUID)
				if named := g.sandbox(name).Annotations[displacedAnnotation]; named != before.Annotations[displacedAnnotation] {
					t.Errorf("the old Sandbox recorded displacement of %q while the destination cache was refused", named)
				}
				return
			}

			if err != nil || next.Sandbox == nil || next.Sandbox.PodUID == old.Sandbox.PodUID {
				t.Fatalf("Resume with the moved stream and ready destination cache = %+v, %v, want a replacement for %s", next, err, old.Sandbox.PodUID)
			}
			if changes := steps(t, writes, name); !slices.Contains(changes, "suspend") || !slices.Contains(changes, "run") {
				t.Fatalf("the ready-cache replacement did not suspend and relaunch the Sandbox: %v", writes)
			}
			if named := g.sandbox(name).Annotations[displacedAnnotation]; named != old.Sandbox.PodUID {
				t.Fatalf("the changed stream did not record displacement of pod %s: annotation %q", old.Sandbox.PodUID, named)
			}
			if len(planned.all()) != 0 || len(displaced.all()) != 0 || len(roundChecks) != 0 {
				t.Fatalf("the forced replacement of a retained pod reported displacement work or used an update round: %v/%v, round checks %v", planned.all(), displaced.all(), roundChecks)
			}
			pod := wantRetainedPod(next.Sandbox.PodUID)
			if repo, named := fetchRepository(pod); !named || repo != to {
				t.Fatalf("the replacement pod names repository %s (named=%t), want %s", repo, named, to)
			}
			if got := connectOf(t, pod, podContainer(spec.Role)); got != movedStreamURL {
				t.Fatalf("the replacement launcher dials %q, want the new stream %q", got, movedStreamURL)
			}
			g.eventually("the new pod's launcher to report the accepted Start on the moved stream", func() bool {
				state, connected := restarted.launchers.State(spec.Claim, next.Sandbox.PodUID)
				return connected && state.Child != nil && state.Child.Generation == spec.Generation
			})
			start := lastStart(t, g, spec.Claim)
			env := startEnv(start)
			thread, transcript := env[runtime.CodexResumeIDVariable], env[runtime.CodexResumeFileVariable]
			if !starts(start) || thread != spec.ResumeSessionID || transcript != spec.ResumeSessionFile {
				t.Fatalf("the new Start names generation %d, thread %q, transcript %q, want generation %d, thread %q, transcript %q",
					start.Generation, thread, transcript, spec.Generation, spec.ResumeSessionID, spec.ResumeSessionFile)
			}
		})
	}
}

func TestCarriedScopedCodexIssueWaitsForTheDestinationCacheBeforeRelabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ready bool
	}{
		{"broken_service", false},
		{"ready_service", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scopedCodexIssueInANewTree(t, tc.ready, false)
		})
	}
}

func TestACarriedScopedCodexIssueKeepsItsPodUntilTheRoundForItsNewRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ready bool
	}{
		{"broken_service", false},
		{"ready_service", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scopedCodexIssueInANewTree(t, tc.ready, true)
		})
	}
}

func scopedCodexIssueInANewTree(t *testing.T, ready, carried bool) {
	t.Helper()
	spec := childSpec(t)
	spec.Tree, spec.Backend, spec.KeepIssueVolume = testTree, runtime.BackendCodex, true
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
	name := old.Sandbox.Name
	before := g.sandbox(name)
	if before == nil || before.mode() != modeRunning || before.Labels[labelTree] != labelValue(testTree) || !ownsScopedVolume(before) {
		t.Fatalf("the child's old tree did not leave a running scoped Sandbox: %+v", before)
	}
	first := lastStart(t, g, spec.Claim)
	claimName := IssueClaimName(spec.Claim)
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: claimName, Namespace: testNamespace, UID: "carried-scoped-pvc"},
		Spec:       *before.Spec.VolumeClaimTemplates[0].Spec.DeepCopy(),
		Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
	pvc.Spec.VolumeName = "carried-scoped-disk"
	claims := g.kube.CoreV1().PersistentVolumeClaims(testNamespace)
	if _, err := claims.Create(g.ctx, pvc, metav1.CreateOptions{}); err != nil {
		t.Fatalf("record the old tree's bound PVC: %v", err)
	}
	assertRetained := func(uid, sandboxTree, podTree string, repo ghrepo.Repository) {
		t.Helper()
		current := g.sandbox(name)
		if current == nil || current.UID != before.UID || current.mode() != modeRunning || current.Labels[labelTree] != labelValue(sandboxTree) ||
			!ownsScopedVolume(current) || !slices.EqualFunc(current.Spec.VolumeClaimTemplates, before.Spec.VolumeClaimTemplates, sameClaimTemplate) {
			t.Fatalf("Sandbox after carry = %+v, want original UID %s running under %s with the same scoped volume", current, before.UID, sandboxTree)
		}
		retained, err := claims.Get(g.ctx, claimName, metav1.GetOptions{})
		if err != nil || retained.UID != pvc.UID || retained.Spec.VolumeName != pvc.Spec.VolumeName || retained.Status.Phase != corev1.ClaimBound {
			t.Fatalf("the carry changed the retained PVC %s: %+v, %v", pvc.UID, retained, err)
		}
		pod := g.pod(name)
		if pod == nil || string(pod.UID) != uid || pod.DeletionTimestamp != nil || pod.Labels[labelTree] != labelValue(podTree) {
			t.Fatalf("pod after carry = %+v, want live pod %s of tree %s", pod, uid, podTree)
		}
		if got, named := fetchRepository(pod); !named || got != repo {
			t.Fatalf("pod %s records repository %s (named=%t), want %s", uid, got, named, repo)
		}
		if disk := scopedIssueDisk(t, pod); disk.PersistentVolumeClaim == nil || disk.PersistentVolumeClaim.ClaimName != claimName {
			t.Fatalf("pod %s does not mount the carried PVC %s: %+v", uid, claimName, disk)
		}
	}

	if err := g.r.Release(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &old}); err != nil {
		t.Fatalf("release the role in its old tree: %v", err)
	}
	g.eventually("the old pod's launcher to report that its role stopped", func() bool {
		state, connected := g.r.launchers.State(spec.Claim, old.Sandbox.PodUID)
		return connected && state.Child == nil && state.LastExit != nil && state.LastExit.Generation == first.Generation
	})
	g.store.mu.Lock()
	if carried {
		g.store.homes[spec.Issue] = spec.Issue
	}
	g.store.running[spec.Issue] = runningClaim{tree: spec.Issue, claim: string(spec.Claim) + ":launching"}
	g.store.mu.Unlock()
	sandboxTree := testTree
	if carried {
		g.store.close(testTree)
		if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
			t.Fatalf("clean up the old tree after the child acquired a live home: %v", err)
		}
		sandboxTree = spec.Issue
		assertRetained(old.Sandbox.PodUID, sandboxTree, testTree, from)
	}

	prepareScopedReplacementCache(t, g, to, ready)
	cacheErr := g.r.CheckIssueRepositoryCache(g.ctx, spec.Issue, to)
	if ready && cacheErr != nil || !ready && (cacheErr == nil || !strings.Contains(cacheErr.Error(), "has no controller")) {
		t.Fatalf("the carried child's destination cache (ready=%t) = %v", ready, cacheErr)
	}
	spec = nextGeneration(spec, 2)
	spec.Tree, spec.Repository = spec.Issue, to
	spec.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	spec.ResumeSessionFile = filepath.Join("/legion/scratch/state/implementer/codex", string(spec.Claim), "1/sessions/rollout-2026-01-01T12-00-00-"+spec.ResumeSessionID+".jsonl")
	g.clearActions()
	next, err := g.r.Resume(g.ctx, &old, spec)
	writes := g.writes()
	if carried || !ready {
		var awaiting *runtime.AwaitingPodRound
		if !errors.As(err, &awaiting) || awaiting.Pod.Sandbox == nil || awaiting.Pod.Sandbox.PodUID != old.Sandbox.PodUID {
			t.Errorf("Resume into the new tree (destination cache ready %t, Sandbox already in that tree %t) = %+v, %v, want a typed wait on original pod %s",
				ready, carried, next, err, old.Sandbox.PodUID)
		}
		if len(writes) != 0 {
			t.Errorf("Resume wrote Kubernetes resources before the pod could hold the new repository: %v", writes)
		}
		if start := lastStart(t, g, spec.Claim); start.Generation != first.Generation {
			t.Errorf("Resume sent a Start for generation %d before the pod could hold the new repository", start.Generation)
		}
		assertRetained(old.Sandbox.PodUID, sandboxTree, testTree, from)
		if carried && ready {
			spec.DefaultBranch = "release/carried"
			if err := g.r.ReplaceIssuePodInRepository(g.ctx, spec.Issue, old.Sandbox.PodUID, to, spec.DefaultBranch, func(ctx context.Context) error {
				return g.r.CheckIssueRepositoryCache(ctx, spec.Issue, to)
			}); err != nil {
				t.Fatalf("the round for the new repository: %v", err)
			}
			pod := g.pod(old.Sandbox.Name)
			if pod == nil || string(pod.UID) == old.Sandbox.PodUID {
				t.Fatalf("the round left pod %+v, want a successor to %s", pod, old.Sandbox.PodUID)
			}
			assertRetained(string(pod.UID), spec.Tree, spec.Tree, to)
			if branch, _ := initFlag(pod.Spec, "--default-branch"); branch != spec.DefaultBranch {
				t.Fatalf("replacement pod uses default branch %q, want %q", branch, spec.DefaultBranch)
			}
			if got := g.sandbox(pod.Name).Annotations[roundDisplacedAnnotation]; got != old.Sandbox.PodUID {
				t.Fatalf("replacement displaced pod %q, want %q", got, old.Sandbox.PodUID)
			}
			spec = nextGeneration(spec, 3)
			after, err := g.r.Resume(g.ctx, &old, spec)
			if err != nil || after.Sandbox == nil || after.Sandbox.PodUID != string(pod.UID) {
				t.Fatalf("the launch after the round = %+v, %v, want the replacement pod %s", after, err, pod.UID)
			}
			g.eventually("the new pod's launcher to accept the resumed generation", func() bool {
				state, connected := g.r.launchers.State(spec.Claim, after.Sandbox.PodUID)
				return connected && state.Child != nil && state.Child.Generation == spec.Generation
			})
		}
		return
	}

	if err != nil || next.Sandbox == nil || next.Sandbox.PodUID == old.Sandbox.PodUID {
		t.Fatalf("Resume with a ready destination cache = %+v, %v, want a new pod for tree %s", next, err, spec.Tree)
	}
	relabels := 0
	for _, write := range writes {
		if write.name == name && write.resource == "sandboxes" && write.verb == "patch" &&
			modePatched(t, write.patch, modeSuspended) && strings.Contains(write.patch, labelPatchPath(labelTree)) {
			relabels++
			if !strings.Contains(write.patch, `{"op":"test","path":"/metadata/resourceVersion"`) {
				t.Errorf("the relabel-and-suspend patch %s tests no resourceVersion, want it fenced to the Sandbox it read", write.patch)
			}
		}
	}
	if relabels != 1 {
		t.Fatalf("the carry issued %d relabel-and-suspend patches, want one: %v", relabels, writes)
	}
	assertRetained(next.Sandbox.PodUID, spec.Tree, spec.Tree, to)
	g.eventually("the new tree's launcher to accept the resumed generation", func() bool {
		state, connected := g.r.launchers.State(spec.Claim, next.Sandbox.PodUID)
		return connected && state.Child != nil && state.Child.Generation == spec.Generation
	})
}

func prepareScopedReplacementCache(t *testing.T, g *rig, repo ghrepo.Repository, ready bool) *corev1.Service {
	t.Helper()
	if err := g.r.EnsureRepositoryCache(g.ctx, repo); err != nil {
		t.Fatal(err)
	}
	cacheStored(g, repo)
	cache := CacheSandboxName(testProject, repo)
	g.editPod(cache, "the destination cache pod reports ready", readyCacheSince(*g.now.Load()))
	service, err := g.kube.Tracker().Get(servicesGVR, testNamespace, cache)
	if err != nil {
		t.Fatal(err)
	}
	good := service.(*corev1.Service).DeepCopy()
	if !ready {
		broken := good.DeepCopy()
		broken.OwnerReferences = nil
		if err := g.kube.Tracker().Update(servicesGVR, broken, testNamespace); err != nil {
			t.Fatal(err)
		}
	}
	g.eventually("the destination cache Service status becomes visible", func() bool {
		status, found := g.r.RepositoryCache(repo)
		return found && (ready && status.Ready || !ready && status.State == cacheRefused && strings.Contains(status.Reason, "has no controller"))
	})
	return good
}

func TestScopedCodexResumeUsesThePhysicalCheckoutForRepositoryAliases(t *testing.T) {
	t.Parallel()
	from := ghrepo.MustParse("sjawhar/legion-smoke")
	renamed := ghrepo.MustParse("sjawhar/legion-renamed")
	for _, tc := range []struct {
		name        string
		to, current ghrepo.Repository
		renames     ghrepo.Renames
		named       string
	}{
		{name: "case_only", to: ghrepo.MustParse("sjawhar/LEGION-Smoke"), named: "sjawhar/legion-smoke"},
		{name: "configured_rename", to: renamed, renames: ghrepo.MustRenames(ghrepo.MustRename(from.String(), renamed.String())), named: "sjawhar/legion-renamed"},
		{name: "record_kept_on_the_old_name", to: from, current: renamed, renames: ghrepo.MustRenames(ghrepo.MustRename(from.String(), renamed.String())),
			named: "sjawhar/legion-renamed"},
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
			spec.Repository, spec.CurrentRepository = tc.to, tc.current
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
			want, err := rolestart.WorkspaceDir(from, spec.Issue)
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
			attributes := startEnv(start)[runtime.SpendAttributesVariable]
			if got, named := detectedAttributes(t, attributes)[runtime.SpendRepositoryAttribute]; !named || got != tc.named {
				t.Errorf("the alias launch's %s = %q names %s %q (named: %t), want the repository's current name %s, not the pod's checkout of %s",
					runtime.SpendAttributesVariable, attributes, runtime.SpendRepositoryAttribute, got, named, tc.named, from)
			}
		})
	}
}

func TestALaterRoleStartsInItsStandingPodsFolderWhenOnlyCapitalsDiffer(t *testing.T) {
	t.Parallel()
	recorded, placed := ghrepo.MustParse("sjawhar/Legion-Smoke"), ghrepo.MustParse("sjawhar/legion-smoke")
	renamed := ghrepo.MustParse("sjawhar/legion-renamed")
	architectOf := func(repo ghrepo.Repository) func(*testing.T, string) runtime.SpawnSpec {
		return func(t *testing.T, _ string) runtime.SpawnSpec {
			spec := rootSpec(t)
			spec.Repository = repo
			return spec
		}
	}
	taskWorkerOf := func(repo ghrepo.Repository) func(*testing.T, string) runtime.SpawnSpec {
		return func(t *testing.T, pod string) runtime.SpawnSpec {
			spec := workerSpec(t)
			spec.Repository, spec.TaskScope, spec.TaskPodUID = repo, true, pod
			return spec
		}
	}
	renames := withOptions(func(o *Options) {
		o.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename(placed.String(), renamed.String()))
	})
	for _, pod := range []struct {
		name   string
		rig    func(*testing.T) *rig
		folder func(ghrepo.Repository, string) (string, error)
	}{
		{"a checkout on the pod's disk", func(t *testing.T) *rig { return newRig(t, nil, renames) }, rolestart.WorkspaceDir},
		{"a virtual workspace", func(t *testing.T) *rig {
			ca := gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})
			return newRig(t, []k8sruntime.Object{ca}, renames, withOptions(func(o *Options) { o.Sandbox = virtualSandbox(testVirtual()) }))
		}, VirtualWorkspaceDir},
		{"an adopted warm pod", func(t *testing.T) *rig {
			g := newWarmRig(t, 1, renames)
			g.awaitReadyGuests(1)
			return g
		}, VirtualWorkspaceDir},
	} {
		for _, order := range []struct {
			name         string
			built, works ghrepo.Repository
			first, later func(*testing.T, string) runtime.SpawnSpec
		}{
			{"the architect, then a task's worker", recorded, recorded, architectOf(recorded), taskWorkerOf(placed)},
			{"a task's worker, then the architect", placed, placed, taskWorkerOf(placed), architectOf(recorded)},
			{"the old name of a configured rename, then the new one in its own folder", placed, renamed, architectOf(placed), taskWorkerOf(renamed)},
		} {
			t.Run(pod.name+"/"+order.name, func(t *testing.T) {
				t.Parallel()
				g := pod.rig(t)
				first := order.first(t, "")
				standing := g.spawn(first)
				later := order.later(t, standing.Sandbox.PodUID)
				joined := g.spawn(later)
				if joined.Sandbox.PodUID != standing.Sandbox.PodUID {
					t.Fatalf("the later role started in pod %s, want the standing pod %s", joined.Sandbox.PodUID, standing.Sandbox.PodUID)
				}
				for _, role := range []struct {
					spec runtime.SpawnSpec
					repo ghrepo.Repository
				}{{first, order.built}, {later, order.works}} {
					want, err := pod.folder(role.repo, first.Issue)
					if err != nil {
						t.Fatal(err)
					}
					if got := startEnv(lastStart(t, g, role.spec.Claim))["LEGION_WORKSPACE"]; got != want {
						t.Errorf("%s, launched for %s, started in %q, want %q", role.spec.Claim, role.spec.Repository, got, want)
					}
				}
			})
		}
	}
}

func TestALaterRoleOfAnotherRepositoryTakesNoFolderOfItsStandingPod(t *testing.T) {
	t.Parallel()
	other := ghrepo.MustParse("acme/source")
	for _, tc := range []struct {
		name string
		kept bool
	}{{"with no kept issue volume", false}, {"with a kept issue volume", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(scopedCodexOptions))
			architect, later := rootSpec(t), workerSpec(t)
			architect.KeepIssueVolume, later.KeepIssueVolume, later.Repository = tc.kept, tc.kept, other
			standing := g.spawn(architect)
			if tc.kept {
				var waiting *runtime.AwaitingPodRound
				if _, err := g.r.Spawn(g.ctx, later); !errors.As(err, &waiting) || waiting.Pod.Sandbox.PodUID != standing.Sandbox.PodUID {
					t.Fatalf("Spawn = %v, want a wait for the update round of pod %s", err, standing.Sandbox.PodUID)
				}
				return
			}
			joined := g.spawn(later)
			want, err := rolestart.WorkspaceDir(other, later.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if got := startEnv(lastStart(t, g, later.Claim))["LEGION_WORKSPACE"]; joined.Sandbox.PodUID != standing.Sandbox.PodUID || got != want {
				t.Errorf("the role of %s started in pod %s and folder %q, want pod %s and its own folder %q",
					other, joined.Sandbox.PodUID, got, standing.Sandbox.PodUID, want)
			}
		})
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
