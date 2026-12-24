package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func checkoutRepositoryDrift(token claim.Token) runtime.DriftReason {
	return runtime.DriftReason{Kind: runtime.DriftCheckoutRepository,
		Text: "checkout of acme/gadgets by " + string(token) + " waits for pod " + podUpdatePod + ", a clone of " + podUpdateRepo}
}

func (r *podUpdateRig) checkoutWaits(role claim.Role) runtime.DriftReason {
	r.t.Helper()
	token := r.tokens[role]
	reason := checkoutRepositoryDrift(token)
	r.refuseUntilReplaced(role)
	r.diesRefused(role)
	r.rt.ScriptPodDrift(token, reason)
	return reason
}

func TestARoundReplacesThePodForACheckoutOfAnotherRepositoryAndTheWaitingLaunchStartsAfter(t *testing.T) {
	t.Parallel()
	members := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester), readyWorker(claim.RoleReviewer))
	reason := rig.checkoutWaits(claim.RoleReviewer)

	rig.tick()
	for _, role := range members {
		if c := rig.awaitAsked(role, podUpdateRound); c.UpdateReasons != reason.Text {
			t.Errorf("the %s's round records reasons %q, want the checkout's wait read through the reviewer, %q, with no mark of a drift that breaks",
				role, c.UpdateReasons, reason.Text)
		}
	}
	if replaced := rig.replacements(); len(replaced) != 0 {
		t.Fatalf("the pod was replaced %+v before its roles answered the round", replaced)
	}
	if c := rig.claimOf(claim.RoleReviewer); c.Locator != nil {
		t.Fatalf("the reviewer records a process %+v while its launch waits for the round", c.Locator)
	}

	rig.answerAskedRound(members...)
	rig.tick()
	replaced := rig.awaitReplacement(1, "for the checkout once its roles answered")
	if got := replaced[0].Pod; got.Claim != rig.tokens[claim.RoleImplementer] || podOf(got.Locator) != podUpdatePod {
		t.Errorf("ReplacePod was asked %+v, want pod %s through the implementer's process", got, podUpdatePod)
	}
	rig.retryLaunch()
	rig.awaitClaim(claim.RoleReviewer, "its launch after the replacement to record a process", func(c supervise.Claim) bool { return c.Locator != nil })
}

func TestACheckoutsWaitThatBeganAfterAKeepOpensTheRound(t *testing.T) {
	t.Parallel()
	members := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester), readyWorker(claim.RoleReviewer))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundChanged)
	rig.keptByTheControllersRound(append(members, claim.RoleReviewer)...)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)

	rig.clock.advance(time.Minute)
	rig.checkoutWaits(claim.RoleReviewer)
	rig.sweepsSettled(1)
	for _, role := range members {
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
			t.Errorf("the %s records round %q after the checkout began to wait, want %q: the keep was read before the wait began",
				role, c.UpdateRound, podUpdateRound)
		}
	}
}

func TestAKeepThatHoldsACheckoutsWaitTellsTheControllerItsRole(t *testing.T) {
	t.Parallel()
	members := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester), readyWorker(claim.RoleReviewer))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundChanged)
	reason := rig.checkoutWaits(claim.RoleReviewer)

	rig.tick()
	rig.answerAskedRound(members...)
	rig.tick()
	rig.roundEndsKept("over the checkout's wait", members...)
	rig.sweepsSettled(1)
	told := rig.wantPodWaitToldOnce("the keep that holds back the checkout's round", claim.RoleReviewer)
	if !strings.Contains(told, reason.Text) || !strings.Contains(told, "reviewer of "+podUpdateIssue+" cannot start") {
		t.Errorf("the controller was told %q, want the reviewer named as unable to start and the checkout's reason %q", told, reason.Text)
	}
}
