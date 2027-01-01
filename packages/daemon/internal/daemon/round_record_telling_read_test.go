package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestOverlappingPodReplacementRecordsSettleTheRoundAfterRestart(t *testing.T) {
	t.Parallel()
	for _, reasons := range []string{roundBreakingDrift, requestedPodUpdateReasons} {
		t.Run(reasons, func(t *testing.T) {
			rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued, session: true,
				contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: reasons, unasked: true})
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			if err := rig.s.recordLaunchTakes(rig.ctx, movedFacetTaken(rig, "launch-pod-1")); err != nil {
				t.Fatal(err)
			}
			replace := podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: reasons, by: viaIssue}
			if _, ok := rig.s.recordRoundReplacement(rig.ctx, replace); !ok {
				t.Fatal("record the round's replacement by issue")
			}
			next := rig.restart()
			next.rt.ScriptSuspendedOver(podUpdatePod)
			next.rt.ScriptIssuePod(podUpdateIssue, "")
			next.awaitSwept(claim.RoleImplementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			next.wantLaunchSettlement("after the restart")
			if got := next.issueReplacements(); len(got) != 0 {
				t.Fatalf("runtime repeated a replacement that already landed: %+v", got)
			}
		})
	}
}
