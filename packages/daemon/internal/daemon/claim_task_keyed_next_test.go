package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// In v-silence-sweep (R42 of dispatch://INFRA-3570), an agent of key k works task x
// and then task y, which needs x, on one claim and in one session. After x completes,
// Envoy stores the card for y, but the agent does not take it. After the daemon's
// wait for that take expires, the plugin must get y's pending delivery (D3), with no launch.
// Reading the claim's position from its previously served entry, x, would give no task (D6).
func TestTheAskOfAKeyedAgentIsAnsweredItsNextTasksDelivery(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"x", "y", "e"}, needs: map[string][]string{"x": nil, "y": {"x"}, "e": {"x", "y"}},
		steps: map[string]string{"x": "implementer:k", "y": "implementer:k", "e": "reviewer"}})
	r.openGate(phase.Implementing)
	starts := r.takeStarts("x")
	agent := starts["x"].agent
	generation := r.d.claim(agent.token).Generation
	agent.turnsAtArrival.Store(false)
	first, _ := taskStepOf(starts["x"].prompt)
	r.workStep(agent, first)

	card := agent.receive()
	for range 3 {
		if next, ok := taskStepOf(card); ok && next.task == "y" {
			break
		}
		r.passOver(agent, card)
		card = agent.receive()
	}
	if next, ok := taskStepOf(card); !ok || next.task != "y" || next.place != 1 {
		t.Fatalf("after completing x, k's agent was given %q, want the first step of y", card.Message)
	}
	if card.EventID == "" || card.DeliveryID == "" || card.Claim != agent.token {
		t.Fatalf("y's publication = %+v, want a stored Envoy card for the same claim %s", card, agent.token)
	}

	// The rig's GetState treats a buffered card as streaming. Drop this one without reporting a take.
	agent.mu.Lock()
	agent.open = slices.DeleteFunc(agent.open, func(event string) bool { return event == card.EventID })
	secret := agent.secret
	agent.mu.Unlock()

	var held api.OperatorClaim
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		held = r.d.claim(agent.token)
		return (held.State == string(supervise.StateIdle) || held.State == string(supervise.StateReady)) &&
			held.Generation == generation && held.Session == agent.session &&
			held.Pending != nil && held.Pending.ID == card.DeliveryID && held.Pending.ConfirmedAt == nil
	}) {
		view, _ := json.Marshal(held)
		t.Fatalf("k's claim never stood between turns holding y's delivery %s unconfirmed in the same session and generation: %s\n%s",
			card.DeliveryID, view, r.diagnose())
	}
	launches := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))

	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		for line := range strings.SplitSeq(r.logs.String(), "\n") {
			if strings.Contains(line, "the agent took no card of the published task within the wait") &&
				strings.Contains(line, `"eventID":"`+card.EventID+`"`) && strings.Contains(line, `"delivery":"`+card.DeliveryID+`"`) {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("the daemon recorded no missed take of y's Envoy card %s for delivery %s\n%s", card.EventID, card.DeliveryID, r.diagnose())
	}

	var answer api.ClaimTaskResponse
	var last string
	answered := testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/task",
			api.ClaimTaskRequest{ClaimToken: agent.token, SessionID: agent.session, Secret: secret}, false)
		last = string(body)
		answer = api.ClaimTaskResponse{}
		return status == http.StatusOK && json.Unmarshal(body, &answer) == nil && answer.DeliveryID != ""
	})
	if !answered || answer.DeliveryID != card.DeliveryID {
		view, _ := json.Marshal(r.d.claim(agent.token))
		t.Fatalf("k's plugin asking claims/task after missing y's card %s was answered %s, want y's stored request under %s (D3); the claim: %s\n%s",
			card.EventID, last, card.DeliveryID, view, r.diagnose())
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
