package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

// Two persisted starts of one role, each naming a second agent of that role whose slot the pod was
// built without (`…-implementer-2` and `…-implementer-3`), open the pod's update round through the
// sweep, with a reason for each that names the slot it waits on: the sweep reads the waits by the
// slot of each start's claim (startsWaitingForPod, waitingStartDrift over waitReasons), not by
// the role, so the two are two reasons rather than one the text dedupe folds. The round is dated
// from the waits, so it opens whatever its rows' age.
func TestTwoStartsWhoseSlotsThePodLacksOpenOneRoundNamingEachThroughTheSweep(t *testing.T) {
	t.Parallel()
	second := agentClaimToken(t, podUpdateIssue, "implementer-2")
	third := agentClaimToken(t, podUpdateIssue, "implementer-3")
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: map[claim.Role]string{
		"implementer-2": podUpdatePod, "implementer-3": podUpdatePod,
	}}}, readyWorker(claim.RoleImplementer))
	rig.startWaitsClaim(claim.RoleImplementer, second, "the start waits for its issue's pod: implementer of "+podUpdateIssue, true)
	rig.startWaitsClaim(claim.RoleImplementer, third, "the start waits for its issue's pod: implementer of "+podUpdateIssue, true)
	rig.tick()
	c := rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	for _, want := range []string{"built without implementer-2, the slot of the claim's agent", "built without implementer-3, the slot of the claim's agent"} {
		if !strings.Contains(c.UpdateReasons, want) {
			t.Errorf("the round records reasons %q, want it to name %q", c.UpdateReasons, want)
		}
	}
}

// A slot the issue's plan names that its pod was built without opens the pod's update round through
// the sweep, with no waiting start, by the drift runtime.PlanSlotsDrift answers (planSlotsDrift in
// groupDrift). A plan read that fails reads the pod as unread, so the sweep opens no round, even
// where a start of the checker waits on the pod and would open one: a failed plan read holds the
// issue before any drift is added. The fault the control catches: the sweep stops calling
// PodSlotsDrift, drops its reason, or reads its error as an empty answer.
func TestThePlansSlotDriftOpensARoundThroughTheSweep(t *testing.T) {
	t.Parallel()
	reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "slots architect, now architect, implementer-2"}
	opens := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{
		slotsDrift: func(string, string) (runtime.DriftReasons, error) { return runtime.DriftReasons{reason}, nil },
	}}, readyWorker(claim.RoleImplementer))
	opens.tick()
	if c := opens.awaitRound(claim.RoleImplementer, podUpdateRound); !strings.Contains(c.UpdateReasons, reason.Text) {
		t.Errorf("the round records reasons %q, want the plan's slot drift %q", c.UpdateReasons, reason.Text)
	}

	fail := errors.New("the database is not answering")
	unread := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{
		lacks:      map[claim.Role]string{checkerRole: podUpdatePod},
		slotsDrift: func(string, string) (runtime.DriftReasons, error) { return nil, fail },
	}}, readyWorker(claim.RoleImplementer))
	unread.startWaits(checkerRole, checkerWaits, true)
	unread.sweepsSettled(3)
	unread.wantNoRound("three sweeps over a pod whose plan read fails, though a start of the checker waits on it: a failed plan read reads the pod as unread before the waiting start's own round can open")
}
