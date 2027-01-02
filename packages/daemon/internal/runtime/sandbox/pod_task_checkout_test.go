package sandbox

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAReviewerCannotStartItsAssignedWorktreeInAKeptPodWithoutLauncherSupport(t *testing.T) {
	t.Parallel()
	g, r, existing := recordedAt(t, "230", Contracts{Daemon: 240, Floor: 230, FirstFloor: 219})
	r.image = nextImage
	if r.workerImageDrift(g.pod(existing.Sandbox.Name)) == nil {
		t.Fatal("the existing pod must differ from the configured worker image")
	}
	g.launcher(otherToken)
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	head := strings.Repeat("a", 40)
	reviewer.ReviewHead = head
	reviewer.TaskWorktree = &runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(reviewer.Issue, "check"), Revision: head}

	loc, err := r.Spawn(g.ctx, reviewer)
	var mismatch runtime.MissingCheckout
	var wait *runtime.AwaitingPodRound
	if loc.Sandbox != nil || !errors.As(err, &mismatch) || mismatch.CheckoutMismatchRevision() != head || errors.As(err, &wait) {
		t.Fatalf("start in kept pod %s = %+v, %v, want a checkout refusal at %s", existing.Sandbox.PodUID, loc, err, head)
	}
	for _, frame := range g.sent(otherToken) {
		if _, started := frame.(shimwire.LauncherStart); started {
			t.Fatal("the incapable launcher was sent a start order")
		}
	}
	if obs, err := r.Probe(g.ctx, existing); err != nil || obs.Kind != runtime.Alive || obs.Locator != existing {
		t.Fatalf("the pod's running role after the refusal = %+v, %v, want the same live generation", obs, err)
	}
}
