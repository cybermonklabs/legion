package sandbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestPinnedProductionTesterLeavesIncompatibleReviewerPodUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		pinned bool
	}{
		{name: "pinned_production_waits", pinned: true},
		{name: "ordinary_launch_reaches_the_same_replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			taskKey := "generated/production/1/default/second"
			sum := sha256.Sum256([]byte(taskKey))
			slot := claim.Agent(fmt.Sprintf("task-%x", sum[:12]))
			worker, err := claim.AgentToken(testProject, testTree, slot)
			if err != nil {
				t.Fatal(err)
			}
			g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)),
				withPlanAgents(map[claim.Agent]claim.Role{slot: claim.RoleTester}))
			reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
			name, oldPod := reviewer.Sandbox.Name, reviewer.Sandbox.PodUID
			before := g.sandbox(name)
			if !ownsKeptVolume(before) || len(before.Spec.VolumeClaimTemplates) != 1 {
				t.Fatalf("the reviewer's Sandbox has no reusable workspace claim: %+v", before.Spec.VolumeClaimTemplates)
			}
			claimName := IssueClaimName(reviewer.Claim)
			pvc := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: claimName, Namespace: testNamespace, UID: "pvc-production-reviewer",
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(before, sandboxGVR.GroupVersion().WithKind("Sandbox"))}},
				Spec: before.Spec.VolumeClaimTemplates[0].Spec,
			}
			if err := g.kube.Tracker().Add(pvc); err != nil {
				t.Fatal(err)
			}
			var taken tookLaunches
			var dueReads int
			r := secondRuntime(t, g, func(o *Options) {
				keptVolumes(SandboxMicroVM)(o)
				o.SessionStore = cloudSQLStore
				o.LaunchTook = taken.record
				o.RoundPodEnds = func(_ context.Context, token claim.Token, uid string, _ ghrepo.Repository) (bool, error) {
					dueReads++
					if token != worker || uid != oldPod {
						t.Errorf("the launch read a replacement for claim %s pod %s, want %s pod %s", token, uid, worker, oldPod)
					}
					return !tc.pinned, nil
				}
			})()
			g.connectRunning(otherToken, reviewer.Sandbox.Generation)
			connectRoundRoles(g, name)
			baseline := g.sendWorkspaceReadControls(otherToken, oldPod)
			drift, err := r.IssuePodDrift(g.ctx, testTree, oldPod, []claim.Role{claim.RoleReviewer})
			if err != nil || !drift.OpensRound() || !slices.Contains(drift.Kinds(), runtime.DriftSessionStore) ||
				slices.Contains(drift.Kinds(), runtime.DriftSupersededDisk) {
				t.Fatalf("reviewer drift = %v, %v, want session-store drift and a reusable disk", drift, err)
			}
			spec := testSpec(t, worker, claim.RoleTester, testTree)
			if tc.pinned {
				spec.ReviewHead = strings.Repeat("b", 40)
				spec.WaitForPodRound = true
			}
			g.launcher(worker)
			installRoundEviction(g, false)
			g.clearActions()
			loc, err := r.Spawn(g.ctx, spec)
			if tc.pinned {
				var wait *runtime.AwaitingPodRound
				if !errors.As(err, &wait) || wait.Pod.Sandbox == nil || wait.Pod.Sandbox.PodUID != oldPod ||
					wait.Pod.Claim != worker || wait.Pod.Sandbox.Generation != spec.Generation || !strings.Contains(wait.Reason, "different session store") {
					t.Fatalf("production did not wait for the exact reviewer Pod: %+v, %v", wait, err)
				}
				if dueReads != 0 || len(g.workspaceReadsSent()) != baseline || len(taken.all()) != 0 || len(dueWorkerEvictions(g)) != 0 {
					t.Fatalf("the pinned launch inspected or began replacing the reviewer Pod %s: due reads=%d, workspace reads=%d, taken=%v, evictions=%v",
						oldPod, dueReads, len(g.workspaceReadsSent()), taken.all(), dueWorkerEvictions(g))
				}
				if state, connected := r.launchers.state(otherToken, oldPod); !connected || state.Child == nil || state.Child.Generation != reviewer.Sandbox.Generation {
					t.Fatalf("the reviewer lost its running child in Pod %s: %+v, connected=%t", oldPod, state, connected)
				}
				held := errors.New("a sibling still holds its turn")
				if err := r.ReplaceIssuePod(g.ctx, testTree, oldPod, func(context.Context) error { return held }); !errors.Is(err, held) {
					t.Fatalf("replacement under the sibling hold = %v, want the due check refusal", err)
				}
				if pod := g.pod(name); pod == nil || string(pod.UID) != oldPod || len(dueWorkerEvictions(g)) != 0 {
					t.Fatalf("the due check did not protect %s: %+v, evictions %v", oldPod, pod, dueWorkerEvictions(g))
				}
				if err := r.ReplaceIssuePod(g.ctx, testTree, oldPod, stillDue); err != nil {
					t.Fatalf("record replacement when the worker is due: %v", err)
				}
				spec.Generation++
				loc, err = r.Spawn(g.ctx, spec)
			} else if dueReads != 1 {
				t.Fatalf("ordinary launch read worker replacement %d times, want one decision", dueReads)
			}
			if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID == oldPod || loc.Claim != worker {
				t.Fatalf("tester did not start on the successor to %s: %+v, %v", oldPod, loc, err)
			}
			assertDuePreparationFor(t, g, name, launcherOf(slot))
			if err := r.ReplaceIssuePod(g.ctx, testTree, oldPod, func(context.Context) error {
				return errors.New("the predecessor's due check must not run against its successor")
			}); err != nil {
				t.Fatal(err)
			}
			if pod := g.pod(name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID || g.sandbox(name).UID != before.UID ||
				!slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool {
					return v.Name == issueVolume && v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claimName
				}) {
				t.Fatalf("the replacement changed its retained Sandbox or disk, or lost the successor %s: %+v", loc.Sandbox.PodUID, pod)
			}
			observed, err := g.kube.CoreV1().PersistentVolumeClaims(testNamespace).Get(g.ctx, claimName, metav1.GetOptions{})
			if err != nil || observed.UID != pvc.UID || !ownedBySandbox(observed.OwnerReferences, before.UID) {
				t.Fatalf("the successor lost the exact claim %s: %+v, %v", pvc.UID, observed, err)
			}
			if got := len(g.workspaceReadsSent()); got != baseline || !slices.Equal(dueWorkerEvictions(g), []types.UID{types.UID(oldPod)}) {
				t.Fatalf("workspace reads = %d, want %d; evictions %v, want only %s", got, baseline, dueWorkerEvictions(g), oldPod)
			}
		})
	}
}

func TestExactReplacementRefusesThePrePodOwnedDisk(t *testing.T) {
	t.Parallel()
	const oldPod = "uid-pod-old"
	var recorded tookLaunches
	g := supersededIssue(t, withOptions(func(o *Options) {
		o.LaunchTakes = func(ctx context.Context, taken runtime.TakenPod) error {
			recorded.record(ctx, taken)
			return nil
		}
	}))
	g.connectRunning(otherToken, 1)
	g.eventually("the legacy Pod's reviewer to report its child", func() bool {
		state, connected := g.r.launchers.state(otherToken, oldPod)
		return connected && state.Child != nil && state.Child.Generation == 1
	})
	baseline := g.sendWorkspaceReadControls(otherToken, oldPod)
	spec := workerSpec(t)
	name := SandboxName(spec.Claim)
	before := g.sandbox(name)
	drift, err := g.r.IssuePodDrift(g.ctx, testTree, oldPod, []claim.Role{claim.RoleReviewer})
	if err != nil || !drift.OpensRound() || !slices.Contains(drift.Kinds(), runtime.DriftSupersededDisk) {
		t.Fatalf("legacy disk precondition: drift %v, %v", drift, err)
	}
	spec.WaitForPodRound, spec.ReviewHead = true, strings.Repeat("b", 40)
	g.clearActions()
	if loc, err := g.r.Spawn(g.ctx, spec); loc.Sandbox != nil || !errors.Is(err, runtime.ErrScopedVolumeIncompatible) {
		t.Fatalf("pinned launch into the legacy Pod = %+v, %v, want the unsupported disk refusal", loc, err)
	}
	dueCalled := false
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, oldPod, func(context.Context) error {
		dueCalled = true
		return nil
	}); !errors.Is(err, runtime.ErrScopedVolumeIncompatible) || dueCalled {
		t.Fatalf("the legacy disk was not refused before recording the replacement: due=%t, err=%v", dueCalled, err)
	}
	spec.WaitForPodRound, spec.ReviewHead = false, ""
	if loc, err := g.r.Spawn(g.ctx, spec); loc.Sandbox != nil || !errors.Is(err, runtime.ErrScopedVolumeIncompatible) {
		t.Fatalf("ordinary launch into the legacy Pod = %+v, %v, want the unsupported disk refusal", loc, err)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != oldPod || pod.DeletionTimestamp != nil || g.sandbox(name).UID != before.UID ||
		len(recorded.all()) != 0 || len(g.writes()) != 0 || len(g.workspaceReadsSent()) != baseline {
		t.Fatalf("legacy refusal did not preserve Pod %s and its workspace: pod %+v, recorded %+v, writes %v, reads %d", oldPod, pod, recorded.all(), g.writes(), len(g.workspaceReadsSent()))
	}
	if state, connected := g.r.launchers.state(otherToken, oldPod); !connected || state.Child == nil || state.Child.Generation != 1 {
		t.Fatalf("the legacy refusal stopped its reviewer: %+v, connected=%t", state, connected)
	}
}

func TestPinnedProductionTesterAttachesToCompatibleReviewerPod(t *testing.T) {
	t.Parallel()
	round := errors.New("the production launch consulted the replacement round during an attach")
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.RoundPodEnds = func(context.Context, claim.Token, string, ghrepo.Repository) (bool, error) {
			return false, round
		}
	}))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	spec := workerSpec(t)
	spec.ReviewHead = strings.Repeat("b", 40)
	spec.WaitForPodRound = true
	g.launcher(spec.Claim)
	tester, err := g.r.Spawn(g.ctx, spec)
	if err != nil || tester.Sandbox == nil || tester.Sandbox.PodUID != reviewer.Sandbox.PodUID || len(g.workspaceReadsSent()) != 0 {
		t.Fatalf("the production tester did not attach without inspecting the reviewer's Pod %s: locator %+v, reads %v, error %v",
			reviewer.Sandbox.PodUID, tester, g.workspaceReadsSent(), err)
	}
}

func TestPinnedProductionTesterKeepsALivePodMissingFromTheInformer(t *testing.T) {
	t.Parallel()
	var taken tookLaunches
	g := supersededIssue(t, withOptions(func(o *Options) { o.LaunchTook = taken.record }))
	spec := workerSpec(t)
	spec.ReviewHead = strings.Repeat("b", 40)
	spec.WaitForPodRound = true
	g.connectRunning(otherToken, 1)
	g.launcher(spec.Claim)
	const oldPod = "uid-pod-old"
	name := SandboxName(spec.Claim)
	got := g.r.storedPod(name)
	if got == nil || string(got.UID) != oldPod || got.Status.Phase != corev1.PodRunning {
		t.Fatalf("missing the original running reviewer Pod: %+v", got)
	}
	before, err := g.r.readSandbox(g.ctx, name)
	if err != nil || before == nil {
		t.Fatalf("read the original Sandbox: %+v, %v", before, err)
	}
	if err := g.r.pods.GetStore().Delete(got); err != nil {
		t.Fatal(err)
	}
	if current, err := g.r.apiPod(g.ctx, name); err != nil || current == nil || string(current.UID) != oldPod || g.r.storedPod(name) != nil {
		t.Fatalf("the stale informer witness needs a live API Pod and no cached Pod: %+v, %v", current, err)
	}
	loc, err := g.r.Spawn(g.ctx, spec)
	var wait *runtime.AwaitingPodRound
	if !errors.Is(err, runtime.ErrTaskPodHeld) || !errors.As(err, &wait) || wait.Pod.Sandbox == nil ||
		wait.Pod.Sandbox.PodUID != oldPod || wait.Pod.Claim != spec.Claim || loc.Sandbox != nil {
		t.Fatalf("production replaced or missed the live API Pod: locator=%+v error=%v", loc, err)
	}
	after, err := g.r.readSandbox(g.ctx, name)
	pod, podErr := g.r.apiPod(g.ctx, name)
	if err != nil || podErr != nil || after == nil || after.UID != before.UID || after.mode() != before.mode() ||
		pod == nil || string(pod.UID) != oldPod || len(taken.all()) != 0 {
		t.Fatalf("the old Sandbox or reviewer Pod changed before its round: Sandbox=%+v err=%v; Pod=%+v err=%v; taken=%v",
			after, err, pod, podErr, taken.all())
	}
}

func TestPinnedProductionTesterDoesNotBindToATerminatingPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	spec := workerSpec(t)
	spec.ReviewHead = strings.Repeat("b", 40)
	spec.WaitForPodRound = true
	var prepared bool
	spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
		prepared = true
		return nil
	}
	g.launcher(spec.Claim)
	name := SandboxName(spec.Claim)
	current := g.pod(name)
	if current == nil || string(current.UID) != reviewer.Sandbox.PodUID || current.Status.Phase != corev1.PodRunning {
		t.Fatalf("missing the running reviewer Pod: %+v", current)
	}
	terminating := current.DeepCopy()
	terminating.DeletionTimestamp = &metav1.Time{Time: g.r.now()}
	var freshReads atomic.Int32
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.(k8stesting.GetAction).GetName() != name {
			return false, nil, nil
		}
		if freshReads.Add(1) == 1 {
			return true, current.DeepCopy(), nil
		}
		return true, terminating.DeepCopy(), nil
	})
	loc, err := g.r.Spawn(g.ctx, spec)
	if !errors.Is(err, runtime.ErrTaskPodHeld) || prepared || loc.Sandbox != nil || freshReads.Load() < 2 {
		t.Fatalf("production must hold on the actual same-UID terminating Pod before preparing: locator=%+v error=%v prepared=%t reads=%d",
			loc, err, prepared, freshReads.Load())
	}
}
