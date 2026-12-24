package daemon

import (
	"context"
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

// In v-silence-sweep (R42 of dispatch://INFRA-3570), a's agent declares a wait.
// The issue gives its admission slot back. B's agent takes its Envoy card and
// ends the turn without completing its step. With the step open and no pending
// delivery, its plugin gets the resume task of its own step, with no delivery ID
// (D4). A's agent gets no task while its own wait stands (D2).
func TestTheAskOfAWorkerWithNoTaskIsAnsweredWhileAnotherWorkerOfItsIssueWaits(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(implementerTesterReviewer)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	waiter, asker := starts["a"].agent, starts["b"].agent
	card := starts["b"].prompt
	if held := r.d.claim(asker.token); card.EventID == "" || card.Claim != asker.token ||
		held.Pending == nil || held.Pending.ID != card.DeliveryID || held.Pending.ConfirmedAt == nil {
		t.Fatalf("b's first card %+v left its claim holding %+v, want b's delivery confirmed by its own Envoy card", card, held.Pending)
	}

	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: waiter.token, SessionID: waiter.session, Secret: waiter.secret, WaitingOn: "a check that runs for two hours",
		WakeAt: time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)}, false)
	if status != http.StatusOK {
		t.Fatalf("a's agent declaring a wait of two hours = %d %s, want 200", status, body)
	}
	waiter.endTurn()
	asker.endTurn()
	asker.waitState(supervise.StateIdle)

	released := func() bool {
		var marked bool
		err := r.st.Pool().QueryRow(context.Background(),
			`select released_for_wait_at is not null and not exists (select 1 from slots where issue = $1) from issues where key = $1`,
			r.key).Scan(&marked)
		return err == nil && marked
	}
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, released) {
		t.Fatalf("%s still holds its admission slot after a's agent declared its wait, want it given back for the wait: the premise of this test\n%s",
			r.key, r.diagnose())
	}
	var pending int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from pending_task_deliveries where claim_token = $1`,
		string(asker.token)).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("b's claim holds %d pending deliveries (%v), want none: its first task's delivery was confirmed", pending, err)
	}

	ask := func(c *stepClaimant) api.ClaimTaskResponse {
		t.Helper()
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/task",
			api.ClaimTaskRequest{ClaimToken: c.token, SessionID: c.session, Secret: c.secret}, false)
		if status != http.StatusOK {
			t.Fatalf("the ask of %s for its task = %d %s, want 200", c.token, status, body)
		}
		var answer api.ClaimTaskResponse
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("the answer to the ask of %s, %s: %v", c.token, body, err)
		}
		return answer
	}
	answer := ask(asker)
	if answer.Task == "" || answer.DeliveryID != "" {
		t.Fatalf("the ask of b's agent, idle with its step open and no task, while a's wait gave %s's slot back, was answered %+v: "+
			"want the resume task of b's step and no delivery id", r.key, answer)
	}
	if step, ok := taskStepOf(rigTask{Message: answer.Task}); !ok || step.task != "b" || step.place != 1 || step.phase != string(phase.Implementing) {
		t.Fatalf("the ask of b's agent was answered %q (read as %+v, %t), want the task of b's first step, implementing", answer.Task, step, ok)
	}
	if waited := ask(waiter); waited.Task != "" || waited.DeliveryID != "" {
		t.Fatalf("the ask of a's agent, whose wait stands, was answered %+v, want nothing before the time it named", waited)
	}
	if !strings.Contains(r.logs.String(), `"rule":"D4"`) {
		t.Fatalf("the daemon's log holds no D4 receipt of the ask of b's agent")
	}
}
