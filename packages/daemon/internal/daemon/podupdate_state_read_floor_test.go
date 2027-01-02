package daemon

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func olderPodRig(t *testing.T, state supervise.ClaimState, made int, contracts sandbox.Contracts) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: state, session: true, inPod: true})
	rig.s.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}
	reasons := []runtime.DriftReason{{Kind: runtime.DriftImage, Text: podUpdateTwoReasons}}
	if floor, below := contracts.Below(sandbox.PodContract{Pod: podUpdatePod, Recorded: strconv.Itoa(made), Present: true}); below {
		reasons = append(reasons, floor)
	}
	rig.driftsBy(reasons...)
	return rig
}

func TestAClaudeCodePodMadeBelowTheFloorIsReplacedByAFloorRound(t *testing.T) {
	t.Parallel()
	shipped := sandboxContracts()
	made := shipped.Floor - 1
	if _, below := shipped.Below(sandbox.PodContract{Recorded: strconv.Itoa(api.DaemonAPIVersion), Present: true}); below {
		t.Fatalf("a pod this daemon makes, recorded at %d, reads below this release's floor %d", api.DaemonAPIVersion, shipped.Floor)
	}

	t.Run("a turn holds the pod with no time limit, and its end lets the pod go", func(t *testing.T) {
		t.Parallel()
		rig := olderPodRig(t, supervise.StateWorking, made, shipped)
		rig.tick()
		c := rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		if !strings.Contains(c.UpdateReasons, runtime.BreakingDrift+"contract "+strconv.Itoa(made)+", below the floor "+strconv.Itoa(shipped.Floor)) {
			t.Errorf("the round records reasons %q, want the floor's reason, marked as a drift that breaks", c.UpdateReasons)
		}
		for _, at := range []time.Duration{0, 10 * time.Minute, podUpdateGrace + time.Minute, 24 * time.Hour} {
			rig.clockAt(podUpdateStart.Add(at))
			rig.tick()
			rig.tick()
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("at %s the pod was replaced %d times while the implementer's turn ran", rig.clock.Now(), len(calls))
			}
		}
		rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleImplementer]})
		rig.awaitReplacement(1, "once the implementer's turn ended")
		rig.awaitClaim(claim.RoleImplementer, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	})

	t.Run("a role that answers is replaced before the bound", func(t *testing.T) {
		t.Parallel()
		rig := olderPodRig(t, supervise.StateReady, made, shipped)
		clocks := rig.replacementClocks()
		rig.tick()
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		rig.awaitReplacement(1, "once the implementer answered")
		for _, at := range clocks() {
			if !at.Before(podUpdateBound) {
				t.Fatalf("the replacement was made at %s, want it before the bound %s: the implementer answered", at, podUpdateBound)
			}
		}
	})

	t.Run("control: under a floor at the pod's own number no round opens and nothing replaces the pod", func(t *testing.T) {
		t.Parallel()
		before := sandbox.Contracts{Daemon: api.DaemonAPIVersion, Floor: made}
		for _, state := range []supervise.ClaimState{supervise.StateWorking, supervise.StateReady} {
			rig := olderPodRig(t, state, made, before)
			rig.sweepsSettled(3)
			for _, at := range []time.Time{podUpdateBound, podUpdateBound.Add(podUpdateGrace), podUpdateBound.Add(2 * podUpdateGrace)} {
				rig.clockAt(at)
				rig.tick()
				rig.awaitPosted(claim.RoleImplementer)
			}
			rig.wantNoRound("an implementer " + string(state) + " in a pod at contract " + strconv.Itoa(made) + " past three bounds under the floor " + strconv.Itoa(before.Floor))
			if c := rig.claimOf(claim.RoleImplementer); c.Locator == nil || c.Locator.Sandbox == nil || c.Locator.Sandbox.PodUID != podUpdatePod {
				t.Errorf("the implementer records %+v, want it left in the pod %s", c.Locator, podUpdatePod)
			}
		}
	})
}
