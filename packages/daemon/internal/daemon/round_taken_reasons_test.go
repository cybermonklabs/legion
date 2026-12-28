package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const launchTookRoundLine = "supervise: a launch removed the pod of this update round; the round is over"

func TestALaunchsFinishThatTakesARoundsRecordLogsTheRoundsReasons(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)), onRecord(readyWorker(claim.RoleTester)))
	if _, ok := rig.s.recordRoundReplacement(rig.ctx, podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod,
		reasons: roundEndRestated, by: viaIssue}); !ok {
		t.Fatal("record the round's replacement")
	}
	taken := movedFacetTaken(rig, "launch-took-the-round")
	if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
		t.Fatalf("record the launch's replacement of the round's pod: %v", err)
	}

	rig.s.tellLaunchTook(rig.ctx, taken)

	var ended []map[string]any
	for _, fields := range loggedLines(t, rig.logs.String(), launchTookRoundLine) {
		if fields["msg"] == launchTookRoundLine && fields["round"] == podUpdateRound {
			ended = append(ended, fields)
		}
	}
	if len(ended) != 1 || ended[0]["reasons"] != roundEndRestated {
		t.Errorf("the launch's finish ended the round with %+v, want one line naming the reasons %q the round's record holds", ended, roundEndRestated)
	}
}
