package sandbox

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	policyv1 "k8s.io/api/policy/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestDueReplacementUsesTheRecordedWorkerEvictionRequest(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := workerSpec(t)
	original := g.spawn(tester)
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	name, uid := original.Sandbox.Name, original.Sandbox.PodUID
	if uid == "" || reviewer.Sandbox.PodUID != uid || g.pod(name) == nil {
		t.Fatalf("replacement fixture has tester %s, reviewer %s, and worker %+v", uid, reviewer.Sandbox.PodUID, g.pod(name))
	}
	issue, _, _ := original.Claim.Cut()
	for _, role := range templateRoles(g.sandbox(name)) {
		token := claim.Token(issue + "-" + string(role))
		if _, connected := g.r.launchers.state(token, uid); !connected {
			g.connect(token)
		}
		g.eventually("the bound role launcher to report its state", func() bool {
			_, connected := g.r.launchers.state(token, uid)
			return connected
		})
	}
	g.kube.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		request, ok := action.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
		standing := g.pod(name)
		if !ok || request.Name != name || request.Namespace != testNamespace || standing == nil ||
			request.DeleteOptions == nil || request.DeleteOptions.Preconditions == nil ||
			request.DeleteOptions.Preconditions.UID == nil || *request.DeleteOptions.Preconditions.UID != standing.UID {
			return true, nil, fmt.Errorf("eviction must name the standing Pod and its UID")
		}
		return true, nil, g.kube.Tracker().Delete(podsGVR, request.Namespace, request.Name)
	})
	g.clearActions()
	var checked atomic.Int32
	if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &original}, func(context.Context) error {
		checked.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("authorize replacement of worker %s: %v", uid, err)
	}
	if checked.Load() == 0 {
		t.Fatal("the replacement never checked whether the recorded worker was due")
	}
	tester.Generation, tester.BootToken, tester.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	resumed, err := g.r.Resume(g.ctx, &original, tester)
	if err != nil || resumed.Sandbox == nil || resumed.Sandbox.PodUID == uid {
		t.Fatalf("tester resume after replacement = %+v, %v, want a replacement for %s", resumed, err, uid)
	}
	requests := 0
	for _, action := range g.kube.Actions() {
		if action.GetVerb() != "create" || action.GetResource().Resource != "pods" || action.GetSubresource() != "eviction" {
			continue
		}
		requests++
		request, ok := action.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
		if !ok || request.Name != name || request.Namespace != testNamespace || request.DeleteOptions == nil ||
			request.DeleteOptions.Preconditions == nil || request.DeleteOptions.Preconditions.UID == nil ||
			string(*request.DeleteOptions.Preconditions.UID) != uid {
			t.Errorf("eviction body = %#v, want %s/%s with precondition UID %s", request, testNamespace, name, uid)
		}
	}
	if requests != 1 {
		t.Errorf("authorized worker %s was replaced by %s, but the runtime sent %d Pod eviction requests, want one with the original UID",
			uid, resumed.Sandbox.PodUID, requests)
	}
}
