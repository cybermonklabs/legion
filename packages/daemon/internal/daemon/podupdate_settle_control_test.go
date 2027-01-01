package daemon

import (
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestSettleControlTheLastSweepsReadIsBlindWithoutTheSettle(t *testing.T) {
	var holding atomic.Bool
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	released := false
	free := func() {
		if !released {
			released = true
			holding.Store(false)
			close(release)
		}
	}
	t.Cleanup(free)
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: func(_ claim.Token, ev supervise.Event) {
		if _, opens := ev.(supervise.PodUpdateOpen); opens && holding.Load() {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-release
		}
	}}, readyWorker(claim.RoleImplementer))
	token := rig.tokens[claim.RoleImplementer]
	rig.drifts(podUpdateExchangeDrift)
	rig.refuseUntilReplaced(claim.RoleImplementer)
	rig.diesRefused(claim.RoleImplementer)
	rig.retryLaunch()
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)})
	rig.workers[claim.RoleImplementer] = fake.NewConn()
	rig.conns.Register(token, rig.workers[claim.RoleImplementer])
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitReplacement(1, "through the claim whose launch waits on it")
	rig.awaitClaim(claim.RoleImplementer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.awaitClaim(claim.RoleImplementer, "the launch the round's end makes", func(c supervise.Claim) bool { return c.Locator != nil })
	rig.registerInto(claim.RoleImplementer, podUpdateReplacementPod)
	rig.drifts(podUpdateExchangeDrift)
	holding.Store(true)
	rig.tick()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("SETTLE_CONTROL the read right after the last sweep saw round %q while its open is held, want none", c.UpdateRound)
	}
	t.Log("SETTLE_CONTROL_EARLY_READ_BLIND: the read right after the last sweep saw no round although the sweep opened one")
	testwait.Receive(t, "the last sweep's open to reach the claim's decision", reached)
	free()
	rig.settleAll()
	c := rig.claimOf(claim.RoleImplementer)
	if c.UpdateRound == "" {
		t.Fatal("SETTLE_CONTROL after the settle the claim holds no round, want the round the drift opened")
	}
	t.Logf("SETTLE_CONTROL_SETTLED_READ_SEES: after the settle the claim holds round %q", c.UpdateRound)
}
