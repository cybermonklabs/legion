// The whole-daemon test that the Legion plugin's ask for its agent's task is answered the next
// task of an agent of a key, on the tasks rig (tasksRig, tasks_rig_test.go).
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

// v-silence-sweep's live scenario at the whole daemon (its v125, dispatch://INFRA-3570; R42): an
// agent of key k works task x and then task y, which needs x, on one claim and in one session. Its
// first work, x's step, comes in its start prompt, and it completes it; the plan its architect gave
// then hands the same claim y's step, whose prompt reaches the session and which no turn takes, as
// a delivery the session lost leaves it: the claim between turns, holding y's delivery
// unconfirmed. The test holds that premise before it asks: a fixture that let a turn take y fails
// there, not at the ask. The plugin then asks claims/task as it does between turns, and is answered
// the stored request: y's task under y's delivery id (D3), with no launch.
//
// It fails where the route reads the claim's position from the entry the claim serves, which is
// still x's (api's completionStanding, runOfServedEntry): x is complete, so y's pending delivery
// does not match that position's phase (supervise.HoldsTaskOf), AskTask answers nothing, and the
// route answers no task (D6). A single-node run of v-silence-sweep saw that answer, three asks
// five minutes apart, for the agent whose next task's every send was lost.
func TestTheAskOfAKeyedAgentIsAnsweredItsNextTasksDelivery(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"x", "y", "e"}, needs: map[string][]string{"x": nil, "y": {"x"}, "e": {"x", "y"}},
		steps: map[string]string{"x": "implementer:k", "y": "implementer:k", "e": "reviewer"}})
	r.openGate(phase.Implementing)
	starts := r.takeStarts("x")
	agent := starts["x"].agent
	// The rig's panes begin a turn as each prompt arrives (stepClaimant.turnsAtArrival). x's prompt
	// is taken already; y's must reach the session with no turn taking it.
	agent.turnsAtArrival.Store(false)
	first, _ := taskStepOf(starts["x"].prompt)
	r.workStep(agent, first)

	// The plan's next step for k reaches its session, and no turn takes it.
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
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		held = r.d.claim(agent.token)
		return (held.State == string(supervise.StateIdle) || held.State == string(supervise.StateReady)) &&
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
