package daemon

// Contract entry 20261130025255 (state-read-credential) refuses a read of the state or of an
// issue's record that presents no credential of the daemon. A Claude Code role in a pod an older
// daemon made runs that pod's own claude-envoy, which reads its issue's record with no credential
// before each handoff_complete, so it cannot complete a step under this release (internal/api's
// TestStateReadsRefuseACallerWithoutACredentialOfThisDaemon, the row of a plugin of the release
// before), and no relaunch reaches that plugin (noPluginInstall). The entry raised the floor to
// itself, and a later entry may raise it further (api.DaemonAPIFloor), so the drift read gives such
// a pod the floor kind, which breaks
// (sandbox.Contracts.Below), the sweep opens an update round over it (reconcileIssuePodUpdate), and
// the round replaces the pod: once its role answered, which the old plugin's ready_for_update does
// with no read of the state, or at the round's bound whatever the role does (completePodUpdate).
// The pod built in its place records this daemon's contract and runs the plugin of this release's
// worker image. Under the floor before this entry the same pod's drift is its image's alone, which
// drains, so no round opens and nothing replaces the pod: the role stays on the plugin the daemon
// refuses.

import (
	"context"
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

// contractEntryNumber is the number this build gives the contract entry named slug.
func contractEntryNumber(t *testing.T, slug string) int {
	t.Helper()
	for _, entry := range api.NumberedEntries() {
		if entry.Slug == slug {
			return entry.Number
		}
	}
	t.Fatalf("this build registers no contract entry %s", slug)
	return 0
}

// olderPodRig is a rig over one implementer that runs on Claude Code in state, registered on the
// plugin of contract made, in a pod recorded at made whose image moved (a drift that drains), read
// by the floor rule under contracts: the floor's reason joins the image's where contracts.Below
// reads the pod below the floor.
func olderPodRig(t *testing.T, state supervise.ClaimState, made int, contracts sandbox.Contracts) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: state, session: true, inPod: true, contract: made})
	rig.s.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}
	if exempt, err := noPluginInstall(context.Background(), rig.s.cfg, nil, rig.claimOf(claim.RoleImplementer)); err != nil || !exempt {
		t.Fatalf("noPluginInstall of the Claude Code implementer = %t, %v; want true: no relaunch reaches its pod's plugin", exempt, err)
	}
	reasons := []runtime.DriftReason{{Kind: runtime.DriftImage, Text: podUpdateTwoReasons}}
	if floor, below := contracts.Below(sandbox.PodContract{Pod: podUpdatePod, Recorded: strconv.Itoa(made), Present: true}); below {
		reasons = append(reasons, floor)
	}
	rig.driftsBy(reasons...)
	return rig
}

func TestAClaudeCodePodMadeBeforeTheStateReadCredentialIsReplacedByAFloorRound(t *testing.T) {
	t.Parallel()
	entry := contractEntryNumber(t, "state-read-credential")
	// made is the contract of a daemon before the entry, as the release before records its pods
	// and its plugin states.
	made := entry - 1
	shipped := sandboxContracts()
	if shipped.Floor < entry {
		t.Errorf("this release's floor is %d, want it at or above the state-read-credential entry %d", shipped.Floor, entry)
	}
	if _, below := shipped.Below(sandbox.PodContract{Recorded: strconv.Itoa(api.DaemonAPIVersion()), Present: true}); below {
		t.Fatalf("a pod this daemon makes, recorded at %d, reads below this release's floor %d", api.DaemonAPIVersion(), shipped.Floor)
	}

	t.Run("a role that never answers is replaced at the round's bound", func(t *testing.T) {
		t.Parallel()
		rig := olderPodRig(t, supervise.StateWorking, made, shipped)
		clocks := rig.replacementClocks()
		rig.tick()
		c := rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		if !strings.Contains(c.UpdateReasons, runtime.BreakingDrift+"contract "+strconv.Itoa(made)+", below the floor "+strconv.Itoa(shipped.Floor)) {
			t.Errorf("the round records reasons %q, want the floor's reason, marked as a drift that breaks", c.UpdateReasons)
		}
		for _, at := range []time.Duration{0, 10 * time.Minute, podUpdateGrace - time.Minute} {
			rig.clockAt(podUpdateStart.Add(at))
			rig.tick()
			rig.tick()
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("at %s, before the bound %s, the pod was replaced %d times", rig.clock.Now(), podUpdateBound, len(calls))
			}
		}
		rig.clockAt(podUpdateBound)
		rig.awaitReplacement(1, "at the bound")
		for _, at := range clocks() {
			if at.Before(podUpdateBound) {
				t.Fatalf("a replacement was made at %s, before the bound %s", at, podUpdateBound)
			}
		}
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

	t.Run("control: under the floor before the entry no round opens and nothing replaces the pod", func(t *testing.T) {
		t.Parallel()
		before := sandbox.Contracts{Daemon: api.DaemonAPIVersion(), Floor: contractEntryNumber(t, "reviewer-own-clone"), FirstFloor: api.DaemonAPIFirstFloor}
		if before.Floor > made {
			t.Fatalf("the floor before the entry is %d, above the older pod's contract %d", before.Floor, made)
		}
		for _, state := range []supervise.ClaimState{supervise.StateWorking, supervise.StateReady} {
			rig := olderPodRig(t, state, made, before)
			rig.sweepsSettled(3)
			for _, at := range []time.Time{podUpdateBound, podUpdateBound.Add(podUpdateGrace), podUpdateBound.Add(2 * podUpdateGrace)} {
				rig.clockAt(at)
				rig.tick()
				rig.awaitPosted(claim.RoleImplementer)
			}
			rig.wantNoRound("an implementer " + string(state) + " in a pod at contract " + strconv.Itoa(made) + " past three bounds under the floor " + strconv.Itoa(before.Floor))
			if c := rig.claimOf(claim.RoleImplementer); c.PluginContract != made || c.Locator == nil || c.Locator.Sandbox == nil || c.Locator.Sandbox.PodUID != podUpdatePod {
				t.Errorf("the implementer records contract %d in %+v, want it left on contract %d in the pod %s", c.PluginContract, c.Locator, made, podUpdatePod)
			}
		}
	})
}

// A Claude Code launch keeps its pod's plugin, so a role that cannot take an Envoy task
// needs the pod replaced rather than the process refreshed.
func TestAClaudeCodePodMadeBeforeEnvoyTaskDeliveryIsReplacedByAFloorRound(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	const delivery = "outbox:7"
	entry := api.DaemonAPIEnvoyTaskDelivery()
	made := entry - 1
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{envoyTaskContract: entry},
		podUpdateRole{role: role, state: supervise.StateReady, session: true, inPod: true, contract: made})
	rig.s.cfg.WorkerBackends = map[claim.Role]runtime.Backend{role: runtime.BackendClaude}
	contracts := sandboxContracts()
	reasons := []runtime.DriftReason{driftOf(runtime.DriftImage)}
	if reason, below := contracts.Below(madeAt(made)); below {
		reasons = append(reasons, reason)
	}
	rig.driftsBy(reasons...)

	old := rig.claimOf(role)
	rig.handle(role, supervise.RequestRegister{Claim: old.Token, Generation: old.Generation, Session: old.Session,
		SessionFile: old.SessionFile, CapabilityHash: []byte("capability"), PluginContract: made})
	rig.handle(role, supervise.RequestDeliver{Claim: old.Token, ID: delivery, Task: "Implement the plan."})
	rig.settle(role)
	held := rig.claimOf(role)
	if held.PluginContract != made || held.Generation != old.Generation || held.State != supervise.StateReady ||
		held.Pending == nil || held.Pending.ID != delivery || held.Budgets != (supervise.Budgets{}) ||
		len(rig.published(role)) != 0 || len(rig.launchesOf(role)) != 0 {
		t.Fatalf("the old claim = %+v, published %+v, launches %+v; want the task kept without a publish, charge or in-place relaunch",
			held, rig.published(role), rig.launchesOf(role))
	}

	rig.sweepsSettled(2)
	c := rig.claimOf(role)
	if c.UpdateRound != podUpdateRound {
		t.Fatalf("contract %d, floor %d: the task is still held in pod %s with round %q; want floor round %s to replace the pod",
			made, contracts.Floor, podOf(c.Locator), c.UpdateRound, podUpdateRound)
	}
	if !strings.HasPrefix(c.UpdateReasons, runtime.BreakingDrift+"contract "+strconv.Itoa(made)+", below the floor ") {
		t.Fatalf("round reasons = %q, want the breaking floor reason for contract %d first", c.UpdateReasons, made)
	}
	rig.awaitAsked(role, podUpdateRound)
	rig.signal(role, "a1b2c3d")
	rig.awaitReplacement(1, "after the old claim answered its floor round")
	rig.awaitClaim(role, "its floor round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if sent := rig.published(role); len(sent) != 0 {
		t.Fatalf("the old process was published %+v despite its contract %d", sent, made)
	}

	rig.drifts()
	rig.displacedInto(role, podUpdateReplacementPod)
	rig.settle(role)
	c = rig.claimOf(role)
	sent := rig.published(role)
	if c.Generation <= old.Generation || c.Session != old.Session || len(sent) != 1 || sent[0].DeliveryID != delivery || sent[0].EventID == "" {
		t.Fatalf("the replacement claim = %+v, published %+v; want a new process on the same session to receive %s",
			c, sent, delivery)
	}
}
