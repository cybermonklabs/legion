package api

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// heldReviewerSteps is heldTasks of a plan whose tasks are a and b, `implementer reviewer` each,
// both at their reviewer's step, a's run by the reviewer's own claim and b's by reviewer-2's
// (record.PlanStep.RunsAsAgent), and c, which needs both, waiting. A failed claim held b at its
// reviewer's step; where aHeld, one held a there too, so the issue stands held from reviewing, and
// otherwise a runs, so the issue stands in reviewing. The retry reaches retried, the agent of one
// of the two reviewer claims.
func heldReviewerSteps(t *testing.T, aHeld bool, retried claim.Agent) (*harness, *factRecorder, claim.Token) {
	t.Helper()
	seed := heldTaskSeed{
		phase: phase.Reviewing,
		steps: []record.PlanStep{
			{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
			{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
			{Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
			{Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
		},
		at:      []heldTaskAt{{task: "a", place: 2, held: aHeld}, {task: "b", place: 2, held: true}},
		retried: retried,
	}
	if aHeld {
		seed.phase, seed.hold = phase.Held, &record.Hold{From: phase.Reviewing}
	}
	return heldTasks(t, seed)
}

// A retry of a claim retries the held task of the step that claim runs (record.Issue.StepOfClaimAgent,
// by the rule record.RunningStep states), not the held task of its role: tasks a and b of LEGION-209
// each stand at a reviewer step, a's on the reviewer's own claim and b's on reviewer-2's
// (heldReviewerSteps). With b held and a running, the operator's retry of the reviewer's own claim
// names no held task: its step, a's, runs, so it restarts the phase (intake.RestartPhase), and b
// stays held. With both held, the retry of reviewer-2 names task b, the held task of its step, and
// the workflow releases b alone.
//
// The fault it catches is a retry's held task picked by role (its control: heldTaskOfClaim without
// its read of the claim's step, which names a role's one held task and none of two), under which
// the retry of the reviewer's own claim names b and the workflow refuses it PHASE_NOT_RESTARTED,
// since reviewer-2 works b's step, and the retry of reviewer-2 names no task while two are held and
// is refused TASK_REQUIRED.
func TestARetryOfAClaimRetriesTheHeldTaskOfItsStep(t *testing.T) {
	retry := func(t *testing.T, aHeld bool, retried claim.Agent) (int, string, []intake.Fact, map[string]record.PlanTask) {
		t.Helper()
		h, facts, token := heldReviewerSteps(t, aHeld, retried)
		recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
		return recorder.Code, recorder.Body.String(), facts.recorded(), taskStates(t, h)
	}
	t.Run("the retry of a running step's claim while another task's step of its role is held", func(t *testing.T) {
		code, body, applied, tasks := retry(t, false, "reviewer")
		if code >= http.StatusMultipleChoices {
			t.Fatalf("the retry of the reviewer's own claim = %d, want it taken: its step, a's, runs; body %s", code, body)
		}
		for _, fact := range applied {
			if retried, ok := fact.(intake.RetryOrEscalate); ok {
				t.Fatalf("the retry of the reviewer's own claim applied %+v, want no retry of a held task: its step, a's, runs", retried)
			}
		}
		if b := tasks["b"]; b.State != record.TaskHeld {
			t.Fatalf("after the retry of the reviewer's own claim task b is %s, want it still held", b.State)
		}
	})
	t.Run("the retry of a held step's claim while two steps of its role are held", func(t *testing.T) {
		code, body, applied, tasks := retry(t, true, "reviewer-2")
		if code >= http.StatusMultipleChoices {
			t.Fatalf("the retry of reviewer-2 = %d, want it taken; body %s", code, body)
		}
		var retries []intake.RetryOrEscalate
		for _, fact := range applied {
			if retried, ok := fact.(intake.RetryOrEscalate); ok {
				retries = append(retries, retried)
			}
		}
		if len(retries) != 1 || retries[0].Task != "b" {
			t.Fatalf("the retry of reviewer-2 applied the retries %+v, want one naming task b, the held task of its step", retries)
		}
		if a, b := tasks["a"], tasks["b"]; a.State != record.TaskHeld || b.State != record.TaskRunning {
			t.Fatalf("after the retry of reviewer-2 task a is %s and b %s, want a still held and b running", a.State, b.State)
		}
	})
}
