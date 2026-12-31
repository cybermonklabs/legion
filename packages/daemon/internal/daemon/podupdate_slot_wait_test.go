package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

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

func TestThePlansSlotDriftOpensARoundOnceItsAgentWaits(t *testing.T) {
	t.Parallel()
	reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "slots architect, now architect, implementer-2"}
	opens := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{
		lacks:      map[claim.Role]string{"implementer-2": podUpdatePod},
		slotsDrift: func(string, string) (runtime.DriftReasons, error) { return runtime.DriftReasons{reason}, nil },
	}}, readyWorker(claim.RoleImplementer))
	opens.sweepsSettled(2)
	opens.wantNoRound("two sweeps while the plan names an agent that no start waits for")
	opens.startWaitsClaim(claim.RoleImplementer, agentClaimToken(t, podUpdateIssue, "implementer-2"),
		"the start waits for its issue's pod: implementer of "+podUpdateIssue, true)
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
