package sandbox

import (
	"errors"
	"slices"
	"sync"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type evictions struct {
	mu     sync.Mutex
	sent   []policyv1.Eviction
	answer error
}

func (e *evictions) refuse(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.answer = err
}

func (e *evictions) all() []policyv1.Eviction {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.sent)
}

// answerEvictions records each eviction the runtime sends and answers it as the API server would: a
// refusal set with refuse, else a check of the UID precondition against the pod, and a deletion.
func answerEvictions(g *rig) *evictions {
	e := &evictions{}
	g.kube.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		_, _, _ = g.record(a)
		eviction := a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
		e.mu.Lock()
		e.sent = append(e.sent, *eviction.DeepCopy())
		refusal := e.answer
		e.mu.Unlock()
		if refusal != nil {
			return true, nil, refusal
		}
		pod := g.pod(eviction.Name)
		if pod == nil {
			return true, nil, apierrors.NewNotFound(corev1.Resource("pods"), eviction.Name)
		}
		if want := eviction.DeleteOptions; want != nil && want.Preconditions != nil && want.Preconditions.UID != nil && *want.Preconditions.UID != pod.UID {
			return true, nil, apierrors.NewConflict(corev1.Resource("pods"), eviction.Name, errors.New("the UID in the precondition does not match the UID in the object"))
		}
		g.update(pod, func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now })
		_ = g.kube.Tracker().Delete(podsGVR, testNamespace, eviction.Name)
		return true, &policyv1.Eviction{}, nil
	})
	return e
}

func evictedUIDs(sent []policyv1.Eviction) []types.UID {
	var uids []types.UID
	for _, e := range sent {
		if e.DeleteOptions == nil || e.DeleteOptions.Preconditions == nil || e.DeleteOptions.Preconditions.UID == nil {
			uids = append(uids, "")
			continue
		}
		uids = append(uids, *e.DeleteOptions.Preconditions.UID)
	}
	return uids
}

func podAndSandboxWrites(g *rig, name string) []action {
	var of []action
	for _, w := range g.writes() {
		if w.name == name && (w.resource == "sandboxes" || w.resource == "pods") {
			of = append(of, w)
		}
	}
	return of
}

func TestADueReplacementEvictsItsPodByUIDBeforeItSuspendsTheSandbox(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	sent := answerEvictions(g)
	loc := g.spawn(workerSpec(t))
	name, uid := loc.Sandbox.Name, types.UID(loc.Sandbox.PodUID)
	g.clearActions()

	if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	if got := evictedUIDs(sent.all()); !slices.Equal(got, []types.UID{uid}) {
		t.Fatalf("the replacement sent evictions with UID preconditions %q, want one for %s", got, uid)
	}
	if got := sent.all()[0].Name; got != name {
		t.Fatalf("the eviction names pod %q, want %q", got, name)
	}
	writes := podAndSandboxWrites(g, name)
	evicted := slices.IndexFunc(writes, func(w action) bool { return w.resource == "pods" && w.subresource == "eviction" })
	suspended := slices.IndexFunc(writes, func(w action) bool { return w.resource == "sandboxes" && w.verb == "patch" })
	if evicted < 0 || suspended < evicted {
		t.Fatalf("the replacement wrote %v, want the eviction of the pod before the Sandbox's suspension", writes)
	}
	if slices.ContainsFunc(writes, func(w action) bool { return w.verb == "delete" }) {
		t.Fatalf("the replacement wrote %v, want no delete", writes)
	}
	if mode := g.sandbox(name).mode(); mode != modeSuspended {
		t.Fatalf("the Sandbox is %s after the eviction landed, want it suspended", mode)
	}
}

func TestADisruptionBudgetRefusalKeepsThePodUntilTheRetryEvictsTheSameUID(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	sent := answerEvictions(g)
	loc := g.spawn(workerSpec(t))
	name, uid := loc.Sandbox.Name, types.UID(loc.Sandbox.PodUID)
	known := runtime.Known{Claim: workerToken, Locator: &loc}
	sent.refuse(apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", 10))

	err := g.r.ReplacePod(g.ctx, known, stillDue)
	if !errors.Is(err, runtime.ErrEvictionRefused) {
		t.Fatalf("ReplacePod under a disruption budget = %v, want %v", err, runtime.ErrEvictionRefused)
	}
	if mode := g.sandbox(name).mode(); mode == modeSuspended {
		t.Fatal("the Sandbox is suspended after the disruption budget refused the eviction")
	}
	if pod := g.pod(name); pod == nil || pod.UID != uid {
		t.Fatalf("the pod after the refusal is %+v, want %s still there", pod, uid)
	}

	sent.refuse(nil)
	if err := g.r.ReplacePod(g.ctx, known, stillDue); err != nil {
		t.Fatalf("ReplacePod once the budget allows it: %v", err)
	}
	if got := evictedUIDs(sent.all()); !slices.Equal(got, []types.UID{uid, uid}) {
		t.Fatalf("the evictions carried UIDs %q, want the original %s twice", got, uid)
	}
	if mode := g.sandbox(name).mode(); mode != modeSuspended {
		t.Fatalf("the Sandbox is %s after the retried eviction landed, want it suspended", mode)
	}
}

func TestAnEvictionWhoseUIDNoLongerMatchesLeavesTheSuccessor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	sent := answerEvictions(g)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	stale := types.UID("uid-pod-the-request-was-made-for")

	if err := g.r.evictRoundPod(g.ctx, name, stale); !errors.Is(err, errPodNotTheTarget) {
		t.Fatalf("an eviction of a pod whose UID moved = %v, want %v", err, errPodNotTheTarget)
	}
	if got := evictedUIDs(sent.all()); !slices.Equal(got, []types.UID{stale}) {
		t.Fatalf("the evictions carried UIDs %q, want the one the request was made for", got)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("the successor after the refused eviction is %+v, want %s alive", pod, loc.Sandbox.PodUID)
	}
	if mode := g.sandbox(name).mode(); mode == modeSuspended {
		t.Fatal("the Sandbox is suspended after an eviction of a pod that was not there")
	}
}

func TestAForbiddenEvictionReadsThePermissionAndThePodAndNeverDeletes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		read     func(g *rig, name string, uid types.UID) (bool, k8sruntime.Object, error)
		replaced bool
	}{
		{name: "the same UID", read: func(*rig, string, types.UID) (bool, k8sruntime.Object, error) { return false, nil, nil }},
		{name: "a successor UID", replaced: true, read: func(g *rig, name string, _ types.UID) (bool, k8sruntime.Object, error) {
			successor := g.pod(name).DeepCopy()
			successor.UID = "uid-pod-successor"
			return true, successor, nil
		}},
		{name: "a failed read", read: func(*rig, string, types.UID) (bool, k8sruntime.Object, error) {
			return true, nil, errors.New("the API server is unreachable")
		}},
		{name: "no pod", read: func(_ *rig, name string, _ types.UID) (bool, k8sruntime.Object, error) {
			return true, nil, apierrors.NewNotFound(corev1.Resource("pods"), name)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			sent := answerEvictions(g)
			loc := g.spawn(workerSpec(t))
			name, uid := loc.Sandbox.Name, types.UID(loc.Sandbox.PodUID)
			sent.refuse(apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, name,
				errors.New(`User "legion-daemon" cannot create resource "pods/eviction"`)))
			var reviews []authzv1.ResourceAttributes
			g.kube.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				review := a.(k8stesting.CreateAction).GetObject().(*authzv1.SelfSubjectAccessReview)
				if review.Spec.ResourceAttributes != nil {
					reviews = append(reviews, *review.Spec.ResourceAttributes)
				}
				answer := review.DeepCopy()
				answer.Status = authzv1.SubjectAccessReviewStatus{Allowed: false, Reason: "no RBAC rule allows it"}
				return true, answer, nil
			})
			reads := 0
			g.kube.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.GetSubresource() != "" || a.(k8stesting.GetAction).GetName() != name || len(sent.all()) == 0 {
					return false, nil, nil
				}
				reads++
				return tc.read(g, name, uid)
			})
			g.clearActions()

			err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue)
			if tc.replaced {
				if err != nil {
					t.Fatalf("ReplacePod after a 403 whose pod read found a successor = %v, want the pod taken", err)
				}
			} else if !errors.Is(err, runtime.ErrEvictionRefused) {
				t.Fatalf("ReplacePod after a 403 = %v, want %v", err, runtime.ErrEvictionRefused)
			}
			want := authzv1.ResourceAttributes{Namespace: testNamespace, Verb: "create", Resource: "pods", Subresource: "eviction", Name: name}
			if !slices.Contains(reviews, want) {
				t.Fatalf("the daemon asked access reviews %+v after the 403, want %+v", reviews, want)
			}
			if reads == 0 {
				t.Fatal("the daemon did not read the pod again after the 403")
			}
			if slices.ContainsFunc(g.writes(), func(w action) bool { return w.verb == "delete" }) {
				t.Fatalf("the daemon wrote %v after the 403, want no delete", g.writes())
			}
			if mode := g.sandbox(name).mode(); mode == modeSuspended {
				t.Fatal("the Sandbox is suspended after the 403")
			}
		})
	}
}
