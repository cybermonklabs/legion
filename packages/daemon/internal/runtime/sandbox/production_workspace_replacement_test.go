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
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestPinnedProductionTesterLeavesIncompatibleReviewerPodUnread(t *testing.T) {
	t.Parallel()
	const oldPod = "uid-pod-old"
	for _, tc := range []struct {
		name   string
		pinned bool
	}{
		{name: "pinned_production_waits", pinned: true},
		{name: "ordinary_launch_reaches_the_same_replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var taken tookLaunches
			g := supersededIssue(t, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) { o.LaunchTook = taken.record }))
			g.connectRunning(otherToken, 1)
			g.eventually("the old reviewer's launcher to report its child", func() bool {
				state, connected := g.r.launchers.State(otherToken, oldPod)
				return connected && state.Child != nil && state.Child.Generation == 1
			})
			prior, err := g.r.launcherWorkspaceRead(g.ctx, testTree, oldPod, nil)
			baseline := len(g.workspaceReadsSent())
			if err != nil || baseline != 1 || prior.PodUID != oldPod || !slices.Contains(prior.Commits, tookCommit) {
				t.Fatalf("the old Pod's workspace reader did not observe the fixture's unpublished commit: %d reads, %+v, %v", baseline, prior, err)
			}

			taskKey := "generated/production/1/default/second"
			sum := sha256.Sum256([]byte(taskKey))
			worker, err := claim.AgentToken(testProject, testTree, claim.Agent(fmt.Sprintf("task-%x", sum[:12])))
			if err != nil {
				t.Fatal(err)
			}
			spec := testSpec(t, worker, claim.RoleTester, testTree)
			if tc.pinned {
				spec.ReviewHead = strings.Repeat("b", 40)
				spec.WaitForPodRound = true
			}
			g.launcher(worker)
			loc, err := g.r.Spawn(g.ctx, spec)
			reads, replacements := len(g.workspaceReadsSent()), taken.all()
			if !tc.pinned {
				// ruling: replacement makes no workspace read (E3 ca726aa8)
				if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID == oldPod || reads != baseline || len(replacements) != 1 {
					t.Fatalf("ordinary launch did not replace the old Pod through the disk path: reads %d to %d, replacements %+v, locator %+v, error %v",
						baseline, reads, replacements, loc, err)
				}
				want := takenBy(worker, oldPod, runtime.VolumeAct("uid-sandbox-superseded"), "sjawhar/legion-smoke")
				want.WithPod = true
				taken.want(t, want, "disk shape")
				return
			}
			if reads != baseline || len(replacements) != 0 {
				t.Fatalf("production tester %s inspected or began replacing the live reviewer Pod %s: workspace reads %d to %d, replacement notices %d, resulting locator %+v, error %v",
					worker, oldPod, baseline, reads, len(replacements), loc, err)
			}
			var wait *runtime.AwaitingPodRound
			if !errors.Is(err, runtime.ErrTaskPodHeld) || !errors.As(err, &wait) || wait.Pod.Sandbox == nil ||
				wait.Pod.Sandbox.PodUID != oldPod || wait.Pod.Claim != worker ||
				wait.Pod.Sandbox.Generation != spec.Generation || !strings.Contains(wait.Reason, "disk shape") {
				t.Fatalf("production did not wait for the exact Pod at the disk replacement decision: %+v, %v", wait, err)
			}
			if pod := g.r.storedPod(SandboxName(worker)); pod == nil || string(pod.UID) != oldPod {
				t.Fatalf("the live reviewer Pod %s no longer stands after production startup: %+v", oldPod, pod)
			}
			if state, connected := g.r.launchers.State(otherToken, oldPod); !connected || state.Child == nil || state.Child.Generation != 1 {
				t.Fatalf("the reviewer lost its running child in Pod %s: %+v, connected=%t", oldPod, state, connected)
			}
			drift, err := g.r.IssuePodDrift(g.ctx, testTree, oldPod, []claim.Role{claim.RoleReviewer})
			if err != nil || !drift.OpensRound() || !slices.Contains(drift.Kinds(), runtime.DriftSupersededDisk) {
				t.Fatalf("the Pod sweep could not see the superseded disk of %s in its template: %v, %v", oldPod, drift, err)
			}
			held := errors.New("a sibling still holds its turn")
			if err := g.r.ReplaceIssuePod(g.ctx, testTree, oldPod, func(context.Context) error { return held }); !errors.Is(err, held) {
				t.Fatalf("replacement under the sibling hold = %v, want the due check refusal", err)
			}
			if pod := g.r.storedPod(SandboxName(worker)); pod == nil || string(pod.UID) != oldPod {
				t.Fatalf("the due check did not protect %s: %+v", oldPod, pod)
			}
			if err := g.r.ReplaceIssuePod(g.ctx, testTree, oldPod, stillDue); err != nil {
				t.Fatalf("replace the exact Pod when its round is due: %v", err)
			}
			intermediate := g.pod(SandboxName(worker))
			if intermediate == nil || string(intermediate.UID) == oldPod || !g.waitingForProvision(intermediate) || !beforeLaunchers(intermediate) {
				t.Fatal("the sweep let a successor start against the incompatible volume template")
			}
			if _, connected := g.r.launchers.State(worker, string(intermediate.UID)); connected {
				t.Fatal("the intermediate pod received a role connection before the disk migration")
			}
			spec.Generation++
			next, err := g.r.Spawn(g.ctx, spec)
			if err != nil || next.Sandbox == nil || next.Sandbox.PodUID == oldPod || next.Sandbox.PodUID == string(intermediate.UID) {
				t.Fatalf("the pinned launch could not start after the exact Pod left: %+v, %v", next, err)
			}
			if err := g.r.ReplaceIssuePod(g.ctx, testTree, oldPod, func(context.Context) error {
				return errors.New("the predecessor's due check must not run against its successor")
			}); err != nil {
				t.Fatal(err)
			}
			if pod := g.r.storedPod(SandboxName(worker)); pod == nil || string(pod.UID) != next.Sandbox.PodUID {
				t.Fatalf("the old round displaced the successor %s: %+v", next.Sandbox.PodUID, pod)
			}
			if got := len(g.workspaceReadsSent()); got != baseline {
				t.Fatalf("workspace reads after the due replacement and retry = %d, want %d", got, baseline)
			}
		})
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
