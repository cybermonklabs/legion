package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestALaunchsReplacementAtTheBoundWritesTheBoundsLineOnceThoughItsFinishIsRefused(t *testing.T) {
	t.Parallel()
	launching := releasedUnasked(claim.RoleTester)
	heldAsk := podlessMember(claim.RoleImplementer, supervise.StateLaunching, false)
	launching.reasons, heldAsk.reasons = roundBreakingDrift, roundBreakingDrift
	rig := newPodUpdateRig(t, launching, heldAsk)
	rig.drifts(roundBreakingDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.clockAt(podUpdateBound.Add(time.Minute))
	lift := rig.refuseWorkspaceTaken()
	if ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, rig.tokens[claim.RoleTester], podUpdatePod, roundTestRepository); err != nil || !ends {
		t.Fatalf("the launch's reading of the round = %t, %v; want the pod replaced", ends, err)
	}
	rig.rt.ScriptIssuePod(podUpdateIssue, "")

	rig.wantRoundOpenWhileRefused()
	lift()
	rig.wantToldOnce("once the store takes the row")
	rig.wantRoundEnded()
	if bound := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(bound) != 1 {
		t.Fatalf("the bound's line was written %d times over %d refused finishes and the one the store took, want once: %+v", len(bound), roundSweeps, bound)
	}
	if over := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(over) != 1 || over[0]["atTheBound"] != true || over[0]["atLaunch"] != true {
		t.Fatalf("the round's line was written %+v, want once, for a replacement at a launch that the bound let through", over)
	}
}
