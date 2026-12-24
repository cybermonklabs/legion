package daemon

import (
	"errors"
	"slices"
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

func TestARequestedRoundReplacesItsPodOnceWhateverItsDiskHolds(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(roles[0]), readyWorker(roles[1]))
	rig.answerControllersRound(roles...)
	rig.awaitReplacement(1, "over a disk that holds the heads of dead incarnations, a merge in progress and scratch clones")
	for _, role := range roles {
		rig.awaitSwept(role, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	asks := len(rig.rows(record.OutboxKindUpdateAsk))
	for range roundSweeps {
		rig.tick()
	}
	rig.settleAll()
	for _, role := range roles {
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Fatalf("after the replacement the %s records round %q, want no round over the new pod", role, c.UpdateRound)
		}
	}
	if after := len(rig.rows(record.OutboxKindUpdateAsk)); after != asks {
		t.Fatalf("the sweeps after the replacement queued %d update asks, want none", after-asks)
	}
	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("replacements = %+v, want the one", calls)
	}
}

var roundMetadataCalls = map[string]bool{"PodDrift": true, "IssuePodDrift": true, "IssuePod": true, "PodRepository": true, "Probe": true, "Observe": true}

func (r *podUpdateRig) callsUpTo(from int, replacement string) []string {
	r.t.Helper()
	var methods []string
	for _, call := range r.rt.Calls()[from:] {
		methods = append(methods, call.Method)
		if call.Method == replacement {
			return methods
		}
	}
	r.t.Fatalf("the runtime calls after the round opened are %v, with no %s", methods, replacement)
	return nil
}

func TestAnUpdateRoundReadsNoSandboxBeforeItsReplacement(t *testing.T) {
	t.Parallel()
	readsNoSandbox := func(t *testing.T, methods []string, replacement string, launch ...string) {
		t.Helper()
		for _, method := range methods[:len(methods)-1] {
			if !roundMetadataCalls[method] && !slices.Contains(launch, method) {
				t.Fatalf("the round called the runtime %v up to its %s; %s is neither a read of image, repository, probe or observation metadata nor the launch %v", methods, replacement, method, launch)
			}
		}
	}
	t.Run("a requested round's sweep", func(t *testing.T) {
		t.Parallel()
		roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
		rig := newPodUpdateRig(t, readyWorker(roles[0]), readyWorker(roles[1]))
		from := len(rig.rt.Calls())
		rig.answerControllersRound(roles...)
		rig.awaitReplacement(1, "of the requested round")
		readsNoSandbox(t, rig.callsUpTo(from, "ReplacePod"), "ReplacePod")
	})
	t.Run("a launch into the round's pod", func(t *testing.T) {
		t.Parallel()
		const launching = claim.RoleTester
		rig := newPodUpdateRig(t, controllers(releasedUnasked(launching)), controllers(answeredThenSuspended(claim.RoleImplementer)))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.intoRoundPod(launching)
		from := len(rig.rt.Calls())
		rig.handle(launching, rig.lookStart(launching))
		rig.awaitClaim(launching, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
		readsNoSandbox(t, rig.callsUpTo(from, "ReplaceRoundPodAtLaunch"), "ReplaceRoundPodAtLaunch", "Resume", "Spawn")
	})
}
