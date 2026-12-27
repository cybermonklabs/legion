package sandbox

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func answerEvictionsOverloaded(g *rig, times int32, sent *atomic.Int32) {
	g.kube.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		if n := sent.Add(1); times < 0 || n <= times {
			return true, nil, apierrors.NewTooManyRequests("the API server is handling too many requests", 0)
		}
		return false, nil, nil
	})
}

func TestALaunchSendsAnEvictionTheAPIServerAnsweredOverloadedAgain(t *testing.T) {
	t.Parallel()
	g, r2, loc := roundOverDriftedPod(t)
	recorded := types.UID(loc.Sandbox.PodUID)
	var sent atomic.Int32
	answerEvictionsOverloaded(g, 2, &sent)
	g.clearActions()
	next := resumeTester(t, g, r2, loc)
	if n := sent.Load(); n != 3 {
		t.Fatalf("the launch sent the eviction %d times, want 3: twice answered overloaded, then once more", n)
	}
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{recorded}) {
		t.Fatalf("the eviction that reached the API server named %v, want only the recorded pod %s", evicted, recorded)
	}
	if next.Sandbox.PodUID == string(recorded) {
		t.Fatalf("the tester started in the pod the round decided to replace, %s", recorded)
	}
}

func TestALaunchWhoseEvictionStaysOverloadedFailsClosed(t *testing.T) {
	t.Parallel()
	g, r2, loc := roundOverDriftedPod(t, withTestBootTimeout())
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	var sent atomic.Int32
	answerEvictionsOverloaded(g, -1, &sent)
	spec := testerResume(t)
	_, err := r2.Resume(g.ctx, &loc, spec)
	if err == nil {
		t.Fatalf("Resume whose eviction the API server answers overloaded throughout = %v, want it failed naming the overloaded eviction", err)
	}
	if n := sent.Load(); n < 2 {
		t.Fatalf("the launch sent the eviction %d times, want it sent again before it gave up", n)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded || pod.DeletionTimestamp != nil {
		t.Fatalf("the failed launch left the pod %v, want %s untouched", pod, recorded)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the failed launch left the Sandbox %s, want it running: nothing falls back to a suspension", mode)
	}
	if startedGeneration(g, spec.Generation) {
		t.Fatalf("the tester's generation %d was started, want no role started", spec.Generation)
	}
}

func TestEvictIssuePodRefusesAnIdentityItCannotFence(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, uid := loc.Sandbox.Name, loc.Sandbox.PodUID
	for _, tc := range []struct {
		name  string
		issue string
		pod   runtime.PodIdentity
		want  error
	}{
		{name: "no UID", issue: testTree, pod: runtime.PodIdentity{Name: name}, want: runtime.ErrNoPodIdentity},
		{name: "no name", issue: testTree, pod: runtime.PodIdentity{UID: uid}, want: runtime.ErrNoPodIdentity},
		{name: "another sandbox's pod", issue: testTree, pod: runtime.PodIdentity{Name: "legion-legion-legion-209", UID: uid}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome, err := g.r.EvictIssuePod(g.ctx, tc.issue, tc.pod)
			if err == nil {
				t.Fatalf("EvictIssuePod(%+v) = %s, nil; want it refused before any request", tc.pod, outcome)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("EvictIssuePod(%+v) = %v, want %v", tc.pod, err, tc.want)
			}
			if evicted := evictionsOf(g); len(evicted) > 0 {
				t.Fatalf("the refused call asked to evict %v, want no request at all", evicted)
			}
		})
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != uid {
		t.Fatalf("the refused calls left the pod %v, want %s untouched", pod, uid)
	}
}

func TestEvictIssuePodAnswersEachOutcomeOfTheRecordedIdentity(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, uid := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.setHold(true)

	outcome, err := g.r.EvictIssuePod(g.ctx, testTree, runtime.PodIdentity{Name: name, UID: "uid-pod-of-another-round"})
	if err != nil || outcome != runtime.Replaced {
		t.Fatalf("the eviction of an identity the Sandbox no longer holds = %s, %v; want %s", outcome, err, runtime.Replaced)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != uid {
		t.Fatalf("the refused eviction left the pod %v, want %s untouched", pod, uid)
	}

	g.budget("the-issues-budget", map[string]string{labelIssue: g.pod(name).Labels[labelIssue]})
	outcome, err = g.r.EvictIssuePod(g.ctx, testTree, runtime.PodIdentity{Name: name, UID: uid})
	if err != nil || outcome != runtime.BudgetRefused {
		t.Fatalf("the eviction a disruption budget refuses = %s, %v; want %s", outcome, err, runtime.BudgetRefused)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != uid || pod.DeletionTimestamp != nil {
		t.Fatalf("the refused eviction left the pod %v, want %s untouched", pod, uid)
	}
	if err := g.kube.Tracker().Delete(pdbsGVR, testNamespace, "the-issues-budget"); err != nil {
		t.Fatal(err)
	}

	outcome, err = g.r.EvictIssuePod(g.ctx, testTree, runtime.PodIdentity{Name: name, UID: uid})
	if err != nil || outcome != runtime.Evicted {
		t.Fatalf("the eviction of the recorded identity = %s, %v; want %s", outcome, err, runtime.Evicted)
	}
	if pod := g.pod(name); pod != nil {
		t.Fatalf("after the eviction the pod is still %v", pod)
	}

	outcome, err = g.r.EvictIssuePod(g.ctx, testTree, runtime.PodIdentity{Name: name, UID: uid})
	if err != nil || outcome != runtime.Absent {
		t.Fatalf("the eviction of an identity no pod of that name holds = %s, %v; want %s", outcome, err, runtime.Absent)
	}
}

func TestEvictIssuePodFailsClosedOnARefusalItCannotRead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, uid := loc.Sandbox.Name, loc.Sandbox.PodUID
	refused := apierrors.NewForbidden(corev1.Resource("pods"), name, errors.New("the eviction carries no UID precondition"))
	g.kube.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		return true, nil, refused
	})
	outcome, err := g.r.EvictIssuePod(g.ctx, testTree, runtime.PodIdentity{Name: name, UID: uid})
	if !errors.Is(err, refused) {
		t.Fatalf("the eviction an admission policy refused = %s, %v; want the refusal reported", outcome, err)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != uid {
		t.Fatalf("the refused eviction left the pod %v, want %s untouched", pod, uid)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the Sandbox is %s after the refusal, want it running: a refusal never falls back to a suspension", mode)
	}
}

func TestALaunchWhoseEvictionAnAdmissionPolicyRefusesFailsClosed(t *testing.T) {
	t.Parallel()
	g, r2, loc := roundOverDriftedPod(t)
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	refused := apierrors.NewForbidden(corev1.Resource("pods"), name, errors.New("the eviction names a pod this policy does not admit"))
	g.kube.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		return true, nil, refused
	})
	g.clearActions()
	if _, err := r2.Resume(g.ctx, &loc, testerResume(t)); !errors.Is(err, refused) {
		t.Fatalf("the launch whose eviction an admission policy refused = %v, want the refusal reported", err)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded || pod.DeletionTimestamp != nil {
		t.Fatalf("the refused launch left the pod %+v, want %s untouched", pod, recorded)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the Sandbox is %s after the refusal, want it running: a refusal never falls back to a suspension", mode)
	}
	if startedGeneration(g, 2) {
		t.Fatal("the launch started its role in the pod whose eviction was refused")
	}
	if named := g.sandbox(name).Annotations[roundDisplacedAnnotation]; named != recorded {
		t.Fatalf("the Sandbox names %q as the pod the round decided to replace, want %s kept for the next launch", named, recorded)
	}
}
