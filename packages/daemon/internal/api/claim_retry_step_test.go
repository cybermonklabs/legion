package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

func TestARetryOfAClaimRetriesTheHeldTaskOfItsStep(t *testing.T) {
	t.Parallel()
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
		if a, b := tasks["a"], tasks["b"]; a.State != record.TaskRunning || b.State != record.TaskHeld {
			t.Fatalf("after the retry of the reviewer's own claim task a is %s and b %s, want a running and b still held", a.State, b.State)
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
