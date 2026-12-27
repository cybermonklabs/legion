package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func driftOf(kind runtime.DriftKind) runtime.DriftReason {
	return runtime.DriftReason{Kind: kind, Text: string(kind) + " held, now handed"}
}

func (r *podUpdateRig) sweepsSettled(n int) {
	r.t.Helper()
	for i := range n {
		if i > 0 {
			r.clock.advance(time.Minute)
		}
		r.tick()
		var supervised []claim.Token
		for token := range r.sup.everyMember {
			supervised = append(supervised, token)
		}
		for _, token := range supervised {
			r.awaitPostedOf(token, "the machine of "+string(token))
		}
	}
}

func (r *podUpdateRig) wantNoRound(what string) {
	r.t.Helper()
	for role := range r.tokens {
		if c := r.claimOf(role); c.UpdateRound != "" {
			r.t.Errorf("%s: the %s records round %q for %q, want no round", what, role, c.UpdateRound, c.UpdateReasons)
		}
	}
	if asks := r.asks(); len(asks) > 0 {
		r.t.Errorf("%s: the sweep queued %d update asks, want none: %+v", what, len(asks), asks)
	}
	if replaced := r.replacements(); len(replaced) > 0 {
		r.t.Errorf("%s: the pod was replaced %d times, want never", what, len(replaced))
	}
}

func TestTheStalePluginLaneRelaunchesAClaimInAPodOnAnOlderImage(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true, contract: api.DaemonAPIVersion() - 1},
		readyWorker(claim.RoleTester),
	)
	rig.driftsBy(driftOf(runtime.DriftImage))
	rig.sweepsSettled(2)
	rig.wantNoRound("the sweeps before the lane")
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims for the lane: %v", err)
	}
	rig.s.refreshStalePlugins(rig.ctx, claims, "sweep")
	rig.awaitClaim(claim.RoleImplementer, "the stale claim to be relaunched onto the daemon's plugins", func(c supervise.Claim) bool {
		return c.State == supervise.StateLaunching || c.PluginContract == api.DaemonAPIVersion()
	})
	if resumes := rig.launchesOf(claim.RoleImplementer); len(resumes) == 0 {
		t.Errorf("the lane started no process for the stale implementer")
	}
	if launches := rig.launchesOf(claim.RoleTester); len(launches) > 0 {
		t.Errorf("the lane relaunched the tester, which speaks this daemon's contract: %+v", launches)
	}
	rig.sweepsSettled(2)
	for role := range rig.tokens {
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("the %s records round %q after the lane, want no round over a pod whose drift only drains", role, c.UpdateRound)
		}
	}
	if replaced := rig.replacements(); len(replaced) > 0 {
		t.Errorf("the pod was replaced %d times, want never", len(replaced))
	}
}

func TestAClaudeCodeClaimOnAnotherContractKeepsItsPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleReviewer, state: supervise.StateReady, session: true, inPod: true, contract: api.DaemonAPIVersion() - 1},
	)
	rig.s.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleReviewer: runtime.BackendClaude}
	rig.driftsBy(driftOf(runtime.DriftImage))
	rig.sweepsSettled(3)
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims for the lane: %v", err)
	}
	rig.s.refreshStalePlugins(rig.ctx, claims, "sweep")
	rig.sweepsSettled(2)
	rig.wantNoRound("the sweeps over a pod with a Claude Code claim on another contract")
	if c := rig.claimOf(claim.RoleReviewer); c.State != supervise.StateReady {
		t.Errorf("the Claude Code reviewer is %s, want it left running in its pod", c.State)
	}
	if launches := rig.launchesOf(claim.RoleReviewer); len(launches) > 0 {
		t.Errorf("the lane relaunched the Claude Code reviewer, which no install can move: %+v", launches)
	}
}
