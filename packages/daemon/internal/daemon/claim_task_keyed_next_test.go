package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheAskOfAKeyedAgentIsAnsweredItsNextTasksDelivery(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	markdown := r.planText(tasksPlan{order: []string{"x", "y"}, needs: map[string][]string{"y": {"x"}},
		steps: map[string]string{"x": "implementer:k", "y": "implementer:k"}})
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	markdown += ":::plan_task{#e needs=\"" + ref + "x " + ref + "y\" merges=\"false\" steps=\"implementer:e-prep reviewer\"}\n" +
		"Prepare the branch from its inputs and open its pull request without changing the tree. Review the resulting changes.\n:::\n"
	artifact := r.document("plan.md", markdown)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's keyed plan = %d %s, want 200", r.key, status, body)
	}
	r.openGate(phase.Implementing)
	starts := r.takeStarts("x")
	agent := starts["x"].agent
	agent.turnsAtArrival.Store(false)
	first, _ := taskStepOf(starts["x"].prompt)
	r.workStep(agent, first)

	prompt := agent.receive()
	for range 3 {
		if next, ok := taskStepOf(prompt); ok && next.task == "y" {
			break
		}
		r.passOver(agent, prompt)
		prompt = agent.receive()
	}
	if next, ok := taskStepOf(prompt); !ok || next.task != "y" || next.place != 1 {
		t.Fatalf("after completing x, k's agent was given %q, want the step of y", prompt.Message)
	}
	var held api.OperatorClaim
	stored := r.d.stored(agent.token)
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		held = r.d.claim(agent.token)
		return (claimHeldIn(held, supervise.StateIdle, stored) || claimHeldIn(held, supervise.StateReady, stored)) &&
			held.Pending != nil && held.Pending.ID == prompt.DeliveryID && held.Pending.ConfirmedAt == nil
	}) {
		view, _ := json.Marshal(held)
		t.Fatalf("k's claim never stood between turns holding y's delivery %s unconfirmed, the premise of this test: %s\n%s",
			prompt.DeliveryID, view, r.diagnose())
	}
	launches := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))

	agent.mu.Lock()
	secret := agent.secret
	agent.mu.Unlock()
	var answer api.ClaimTaskResponse
	var last string
	answered := testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/task",
			api.ClaimTaskRequest{ClaimToken: agent.token, SessionID: agent.session, Secret: secret}, false)
		last = string(body)
		answer = api.ClaimTaskResponse{}
		return status == http.StatusOK && json.Unmarshal(body, &answer) == nil && answer.DeliveryID != ""
	})
	if !answered || answer.DeliveryID != prompt.DeliveryID {
		view, _ := json.Marshal(r.d.claim(agent.token))
		t.Fatalf("k's plugin asking claims/task while y's delivery %s stood unconfirmed was answered %s, want y's stored request under %s (D3); the claim: %s\n%s",
			prompt.DeliveryID, last, prompt.DeliveryID, view, r.diagnose())
	}
	if !strings.Contains(answer.Task, "Task: y.") {
		t.Fatalf("the answer's task is %q, want y's", answer.Task)
	}
	if !strings.Contains(r.logs.String(), `"rule":"D3"`) {
		t.Fatalf("the daemon's log holds no D3 receipt of the ask")
	}
	if got := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); got != launches {
		t.Fatalf("the answer launched %d processes, want none", got-launches)
	}
}
