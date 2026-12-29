package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestTheSecondSignOffAtTheSameHeadAfterAReturnReachesMerging(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	r.givePlan("implementer", "tester", "acceptance:owner")
	r.openGate(phase.Implementing)

	headCovered := func(which string) {
		t.Helper()
		stored := r.storedPlan(r.key, 1)
		if stored == nil || !stored.TaskAttestations {
			t.Fatalf("%s's run holds no task attestations after the %s sign-off, so no sign-off reads the task's ancestry and this test proves nothing", r.key, which)
		}
		task, _ := stored.TaskOf("a")
		if task.JoinedHead != stepRecordsHead || task.JoinedInputs["head:a"] != stepRecordsHead {
			t.Fatalf("task a of %s after the %s sign-off has joined head %q and inputs %v, want head:a covering %s from its ancestry read",
				r.key, which, task.JoinedHead, task.JoinedInputs, stepRecordsHead)
		}
	}

	r.runStep("implementer", answerPass, phase.Testing)
	r.runStep("tester", answerPass, phase.Accepting)
	r.runStep("acceptance:owner", answerPass, phase.Merging)
	headCovered("first")

	r.retro()
	merger := r.worker(claim.RoleMerger)
	if told := takeText(merger); !strings.Contains(told, "Phase: merging.") {
		t.Fatalf("the merger's first task = %q, want Phase: merging.", told)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{
		GrantID: merger.grant(),
		To:      phase.Implementing,
		Reason:  "the head needs one more look before it merges",
	}, false); status != http.StatusOK {
		t.Fatalf("the merger's backward move of %s to implementing = %d %s, want 200", r.key, status, body)
	}
	merger.endTurn()
	r.waitPhase(phase.Implementing)

	r.runStep("implementer", answerPass, phase.Testing)
	r.runStep("tester", answerPass, phase.Accepting)
	waiting, _ := r.storedPlan(r.key, 1).TaskOf("a")
	if waiting.JoinedHead != stepRecordsHead {
		t.Fatalf("task a of %s before the second sign-off has joined head %q, want the first sign-off's head %s", r.key, waiting.JoinedHead, stepRecordsHead)
	}
	if covered, ok := waiting.JoinedInputs["head:a"]; ok {
		t.Fatalf("task a of %s before the second sign-off still holds head:a at %s, so that sign-off reads no ancestry and this test proves nothing", r.key, covered)
	}

	if into := r.signOff(r.key); into != phase.Merging {
		t.Fatalf("the owner's second sign-off of %s at the same head moved it into %s, want merging", r.key, into)
	}
	headCovered("second")
	if told := takeText(merger); !strings.Contains(told, "Phase: merging.") {
		t.Fatalf("the merger's task after the second sign-off = %q, want Phase: merging.", told)
	}
	merger.endTurn()
}
