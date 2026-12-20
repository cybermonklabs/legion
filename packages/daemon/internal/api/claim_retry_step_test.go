package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A retry of either of two agents of the same role names the actual claim in RestartPhase. Both
// tasks remain running; the workflow uses that claim to choose the step whose worker restarts.
func TestARetryOfAClaimNamesTheClaimOfItsStep(t *testing.T) {
	for _, agent := range []claim.Agent{"reviewer", "reviewer-2"} {
		t.Run(string(agent), func(t *testing.T) {
			seed := heldTaskSeed{
				phase: phase.Reviewing,
				steps: []record.PlanStep{
					{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
					{Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
					{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
					{Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
					{Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
				},
				at: []heldTaskAt{{task: "a", place: 2}, {task: "b", place: 2}}, retried: agent,
			}
			h, facts, token := heldTasks(t, seed)
			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
			if recorder.Code >= http.StatusMultipleChoices {
				t.Fatalf("retry %s = %d: %s", agent, recorder.Code, recorder.Body)
			}
			var restarts []intake.RestartPhase
			for _, fact := range facts.recorded() {
				if restart, ok := fact.(intake.RestartPhase); ok {
					restarts = append(restarts, restart)
				}
			}
			if len(restarts) != 1 || restarts[0].Claim != token || restarts[0].Role != claim.RoleReviewer {
				t.Fatalf("restart facts = %+v, want the reviewer restart naming %s", restarts, token)
			}
			if tasks := taskStates(t, h); tasks["a"].State != record.TaskRunning || tasks["b"].State != record.TaskRunning {
				t.Fatalf("tasks after retry = %+v, want both running", tasks)
			}
		})
	}
}
