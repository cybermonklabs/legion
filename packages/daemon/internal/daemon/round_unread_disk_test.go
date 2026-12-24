package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const roundSweeps = 3

var errRoundRead = errors.New("Kubernetes did not return the pod's state")

func (r *podUpdateRig) answerRound(drift string, answering ...claim.Role) {
	r.t.Helper()
	r.answerRoundOver(breaking(drift), answering...)
}

func (r *podUpdateRig) answerControllersRound(answering ...claim.Role) {
	r.t.Helper()
	newPodUpdateRoute(r.t, r.s, r.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	r.answerAskedRound(answering...)
}

func controllers(role podUpdateRole) podUpdateRole {
	role.reasons = requestedPodUpdateReasons
	return role
}

func (r *podUpdateRig) noRoundOver(what string, roles ...claim.Role) {
	r.t.Helper()
	asks := len(r.rows(record.OutboxKindUpdateAsk))
	for range roundSweeps {
		r.tick()
	}
	r.settleAll()
	for _, role := range roles {
		if c := r.claimOf(role); c.UpdateRound != "" {
			r.t.Fatalf("%s records round %q %s, want no round", role, c.UpdateRound, what)
		}
	}
	if after := len(r.rows(record.OutboxKindUpdateAsk)); after != asks {
		r.t.Fatalf("the sweeps queued %d update asks %s, want none", after-asks, what)
	}
	if calls := r.replacements(); len(calls) != 0 {
		r.t.Fatalf("the pod was replaced %+v %s, want no replacement", calls, what)
	}
}

func TestANonbreakingRoundReplacesItsPodWithNoRoleProcess(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, controllers(answeredThenSuspended(claim.RoleTester)),
		controllers(podlessMember(claim.RoleReviewer, supervise.StateQueued, false)))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.awaitIssueReplacement("of the requested pod with no role process")
	rig.awaitSwept(claim.RoleTester, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if calls := rig.byIssueAsks(); len(calls) != 1 || calls[0].PodUID != podUpdatePod {
		t.Fatalf("replacement attempts = %+v, want one for pod %s", calls, podUpdatePod)
	}
}

func TestALaunchEndsANonbreakingRoundWithNoRoleProcess(t *testing.T) {
	t.Parallel()
	const launching = claim.RoleTester
	rig := newPodUpdateRig(t, controllers(releasedUnasked(launching)), controllers(answeredThenSuspended(claim.RoleImplementer)))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.intoRoundPod(launching)
	rig.handle(launching, rig.lookStart(launching))
	c := rig.awaitClaim(launching, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 1 || replaced[0].PodUID != podUpdatePod || podOf(c.Locator) == podUpdatePod {
		t.Fatalf("launch replaced %+v and started in %q, want one replacement of %s and a new pod", replaced, podOf(c.Locator), podUpdatePod)
	}
	if launches := rig.launchesOf(launching); len(launches) != 1 {
		t.Fatalf("launches of %s = %v, want one", launching, launches)
	}
}

func TestARoundAtItsBoundWillNotReplaceAPodAfterANewTurnStarts(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.settleAll()
	rig.clockAt(podUpdateBound)
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		rig.clock.advance(time.Second)
		rig.envoyTurn(claim.RoleTester)
	})
	rig.sweepSettled()
	if refused := rig.notDue(); len(refused) != 1 {
		t.Fatalf("replacement callbacks refused = %v, want one", refused)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("a newer turn was not fenced, replacement calls = %+v", calls)
	}
}
