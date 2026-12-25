package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func heldRoundRig(t *testing.T, suspendedBy supervise.SuspendSource) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleArchitect, state: supervise.StateReady, session: true, inPod: true,
			contract: api.DaemonAPIVersion()},
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, session: true,
			contract: api.DaemonAPIVersion(), suspendedBy: suspendedBy},
		readyWorker(claim.RoleTester),
	)
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleArchitect, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.clockAt(podUpdateBound)
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at the bound %s ReplacePod was called %d times under a %s suspension", podUpdateBound, len(calls), suspendedBy)
	}
	return rig
}

func TestPodUpdateTellsTheControllerAloneOfItsOwnOrTheOperatorsHold(t *testing.T) {
	t.Parallel()
	implementer := holdName(t, claim.RoleImplementer)
	for _, tc := range []struct {
		by    supervise.SuspendSource
		words string
	}{
		{by: supervise.SuspendedByOperator, words: "An operator suspended " + implementer + " (suspended). Only the operator can resume it."},
		{by: supervise.SuspendedByController, words: "The controller suspended " + implementer + " (suspended). The controller can resume it."},
	} {
		t.Run(string(tc.by), func(t *testing.T) {
			rig := heldRoundRig(t, tc.by)

			if rows := rig.rows(record.OutboxKindNotice); len(rows) != 0 {
				t.Fatalf("the sweep wrote %d architect notices, want none: the round's one hold is the %s's", len(rows), tc.by)
			}
			stalls := rig.stalls()
			if len(stalls) != 1 {
				t.Fatalf("at the bound the stall was logged %d times, want once: %+v", len(stalls), stalls)
			}
			if !strings.Contains(stalls[0].Reason, tc.words) {
				t.Errorf("the stall says %q, want it to say %q", stalls[0].Reason, tc.words)
			}
			wantWaiting(t, stalls[0],
				map[claim.Role]bool{claim.RoleArchitect: false, claim.RoleImplementer: false, claim.RoleTester: true})
			rig.wantRoundTold(podUpdateRound, claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester)
		})
	}
}
