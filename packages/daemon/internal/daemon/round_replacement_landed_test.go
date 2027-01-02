package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var errWaitedOut = fmt.Errorf("replace the pod: wait out its pod: %w", context.DeadlineExceeded)

var landedRoles = []claim.Role{claim.RoleImplementer, claim.RoleTester}

func stillThere(r *podUpdateRig) *podUpdateRig { return r }

func goneWithItsRoles(r *podUpdateRig) *podUpdateRig {
	for _, role := range landedRoles {
		// The replacement runs the new image, so it does not drift; with no hold, a pod that drifted
		// would open and replace a round of its own.
		r.rt.ScriptPodDrift(r.tokens[role])
		r.displacedInto(role, podUpdateReplacementPod)
	}
	return r
}

func restartedOverIt(r *podUpdateRig) *podUpdateRig {
	next := r.restart()
	next.rt.ScriptSuspendedOver(podUpdatePod)
	return next
}

func TestAReplacementWhoseSuspensionLandedIsFinishedFromKubernetesState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drift string
		after func(*podUpdateRig) *podUpdateRig
	}{
		{name: "breaking pod still present", drift: roundBreakingDrift, after: stillThere},
		{name: "breaking pod gone", drift: roundBreakingDrift, after: goneWithItsRoles},
		{name: "breaking after restart", drift: roundBreakingDrift, after: restartedOverIt},
		{name: "nonbreaking pod still present", drift: podUpdateDrift, after: stillThere},
		{name: "nonbreaking after restart", drift: podUpdateDrift, after: restartedOverIt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.rt.FailReplacePodAfterItsSuspension(errWaitedOut)
			rig.answerRound(tc.drift, landedRoles...)
			rig.awaitReplacement(1, "for the call whose wait ran out once its suspension landed")
			if pending := rig.replacementRecords(); pending != 1 {
				t.Fatalf("pending replacements after lost reply = %d, want one", pending)
			}

			next := tc.after(rig)
			for _, role := range landedRoles {
				next.awaitSwept(role, "its round to end as the replacement it was", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			for range roundSweeps {
				next.tick()
			}
			if pending := next.replacementRecords(); pending != 0 {
				t.Fatalf("pending replacements after reconciliation = %d, want none", pending)
			}
			wantCalls := 0
			if next == rig {
				wantCalls = 1
			}
			if again := next.replacements(); len(again) != wantCalls {
				t.Fatalf("replacement calls = %v, want %d", again, wantCalls)
			}
		})
	}
}

func TestAReplacementRefusedBeforeItsSuspensionRetriesTheSameRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.FailReplacePod(errors.New("the api server refused the suspension"))
	rig.answerRound(roundBreakingDrift, landedRoles...)
	rig.awaitReplacement(1, "for the call the runtime refused")
	for _, role := range landedRoles {
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
			t.Fatalf("the %s records round %q after a refused replacement, want the round still open", role, c.UpdateRound)
		}
	}
	rig.rt.FailReplacePod(nil)
	rig.awaitReplacement(2, "once the runtime takes the replacement")
	for _, role := range landedRoles {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	if pending := rig.replacementRecords(); pending != 0 {
		t.Fatalf("pending replacements after retry = %d, want none", pending)
	}
}
