package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
	if calls := rig.byIssueAsks(); len(calls) != 1 || calls[0].Issue != podUpdateIssue || calls[0].PodUID != podUpdatePod {
		t.Fatalf("replacement attempts = %+v, want one for %s's pod %s", calls, podUpdateIssue, podUpdatePod)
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
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 1 || replaced[0].Spec.Claim != rig.tokens[launching] ||
		replaced[0].PodUID != podUpdatePod || podOf(c.Locator) == podUpdatePod {
		t.Fatalf("launch replaced %+v and started in %q, want %s to replace %s once and start in a new pod", replaced, podOf(c.Locator), rig.tokens[launching], podUpdatePod)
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
	rig.awaitInRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitInRound(claim.RoleTester, podUpdateRound)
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
	if c := rig.claimOf(claim.RoleTester); c.State != supervise.StateWorking || podOf(c.Locator) != podUpdatePod {
		t.Fatalf("the tester is %s in pod %q after the refused replacement, want its turn running in %s", c.State, podOf(c.Locator), podUpdatePod)
	}
}

func TestARequestedRoundReplacesItsPodOnceAndOpensNoSecondRound(t *testing.T) {
	t.Parallel()
	const (
		held = "outbox:41"
		task = "Carry the design on."
	)
	roles := []claim.Role{claim.RoleArchitect, claim.RoleReviewer}
	rig := newPodUpdateRig(t, readyWorker(roles[0]), readyWorker(roles[1]))
	rig.answerControllersRound(roles...)
	architect := roles[0]
	rig.handle(architect, supervise.RequestDeliver{Claim: rig.tokens[architect], ID: held, Task: task, Generation: 1})
	rig.settle(architect)
	old := rig.workers[architect]
	if sent := promptsOf(old, held); len(sent) != 0 {
		t.Fatalf("the architect got %+v after answering the open round, want its task held", sent)
	}
	rig.awaitReplacement(1, "of the requested round")
	for _, role := range roles {
		rig.awaitSwept(role, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	if sent := promptsOf(old, held); len(sent) != 0 {
		t.Fatalf("the old process got %+v after its pod was replaced, want nothing", sent)
	}
	rig.displacedInto(architect, podUpdateReplacementPod)
	testwait.Eventually(t, "the new process to receive the task the round held", func() bool {
		return len(promptsOf(rig.workers[architect], held)) > 0
	})
	if sent := promptsOf(rig.workers[architect], held); len(sent) != 1 || sent[0].Message != task {
		t.Fatalf("the new process got %+v, want the held task %q once", sent, task)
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
