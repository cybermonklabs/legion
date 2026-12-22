// An owner's second sign-off after a return at the same head moves the issue into merging, through
// the whole daemon over the real Dispatch of this package's tests (ownerStepsRig,
// owner_steps_rig_test.go). A tester step before acceptance:owner makes each sign-off read the
// task's ancestry through the outbox (readTaskAttestations). An owner's acceptance raises no entry,
// so only the run of the acceptance tells the second sign-off's read from the first.
package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// TestTheSecondSignOffAtTheSameHeadAfterAReturnReachesMerging walks the plan
// `implementer tester acceptance:owner` to its first sign-off, whose ancestry read covers the
// task's head and moves the issue into merging. The retro beside the merge rates the plan, and the
// merger sends the work back to implementing. The implementer completes again at the same head and
// the tester passes again, which leaves the task's head uncovered, so the owner's second sign-off
// reads the ancestry again: a later run of the acceptance, at the same attempt, entry, head and
// inputs as the first. That sign-off must move the issue into merging again and start the merger.
// A read whose fact key leaves out the run repeats the first read's key, its fact is dropped as a
// duplicate, and the issue stays in accepting: the second sign-off then fails at its wait to leave
// accepting.
func TestTheSecondSignOffAtTheSameHeadAfterAReturnReachesMerging(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	r.givePlan("implementer", "tester", "acceptance:owner")
	r.openGate(phase.Implementing)

	// headCovered fails the test unless an ancestry read covered task a's head at stepRecordsHead,
	// the head of every completion of the walk, once the sign-off named by which moved the issue on.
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

	// The retro beside the merge rates the plan, and the merger, in the turn of its merging task,
	// sends the work back to implementing at the same head.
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

func TestOwnerSignOffRecordsOnlyTheHeadItRead(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	r.givePlan("implementer", "tester", "acceptance:owner")
	r.openGate(phase.Implementing)
	r.runStep("implementer", answerPass, phase.Testing)
	r.runStep("tester", answerPass, phase.Accepting)

	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	signOff := func(commit string) (int, string) {
		status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{
			"grantId": owner.grant(), "issue": r.key, "task": "a", "commit": commit,
		}, false)
		return status, string(body)
	}
	if status, body := signOff(stepRecordsBase); status != http.StatusConflict || !strings.Contains(body, "SIGNOFF_HEAD_MISMATCH") {
		t.Errorf("sign-off of a different commit = %d %s, want 409 SIGNOFF_HEAD_MISMATCH", status, body)
	}
	if got := r.d.state().Issues[r.key].Phase; got != phase.Accepting {
		t.Errorf("after the refused sign-off the issue is in %s, want accepting", got)
	}
	var signed int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from step_sign_offs where issue = $1`, r.key).Scan(&signed); err != nil || signed != 0 {
		t.Fatalf("sign-offs after refusal = %d, %v, want none", signed, err)
	}
	if t.Failed() {
		return
	}
	if status, body := signOff(stepRecordsHead); status != http.StatusOK {
		t.Fatalf("sign-off of the passed commit = %d %s, want 200", status, body)
	}
	r.waitPhase(phase.Merging)
	task, ok := r.storedPlan(r.key, 1).TaskOf("a")
	if !ok || task.PassedHead != stepRecordsHead {
		t.Fatalf("accepted task's passed head = %q (task found: %t), want %s", task.PassedHead, ok, stepRecordsHead)
	}
	var endCommit string
	if err := r.st.Pool().QueryRow(t.Context(), `select end_commit from step_starts where issue = $1 and generation = 1
		and task = 'a' and kind = 'step' and place = 3 and starts = 1 and run = 'ended'`, r.key).Scan(&endCommit); err != nil || endCommit != stepRecordsHead {
		t.Fatalf("acceptance run's end commit = %q, %v, want %s", endCommit, err, stepRecordsHead)
	}
}
