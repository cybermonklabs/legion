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
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheAskOfAWorkerWithNoTaskIsAnsweredWhileAnotherWorkerOfItsIssueWaits(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlanWithInputCheck(implementerTesterReviewer)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	waiter, asker := starts["a"].agent, starts["b"].agent

	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: waiter.token, SessionID: waiter.session, Secret: waiter.secret, WaitingOn: "a check that runs for two hours",
		WakeAt: time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)}, false)
	if status != http.StatusOK {
		t.Fatalf("a's agent declaring a wait of two hours = %d %s, want 200", status, body)
	}
	waiter.endTurn()
	asker.endTurn()
	asker.waitState(supervise.StateIdle)

	keepsSlot := func(when string) {
		t.Helper()
		since := time.Now()
		testwait.Eventually(t, "an admission pass that began "+when, func() bool { return passBeganSince(t, r.logs.String(), since) })
		var kept bool
		if err := r.st.Pool().QueryRow(context.Background(),
			`select released_for_wait_at is null and exists (select 1 from slots where issue = $1) from issues where key = $1`,
			r.key).Scan(&kept); err != nil || !kept {
			t.Fatalf("%s, %s keeps its admission slot: %t (%v), want it kept, since b's step is open beside a's wait\n%s", when, r.key, kept, err, r.diagnose())
		}
	}
	keepsSlot("once a's agent declared its wait")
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
		t.Fatalf("the ask of b's agent, idle with its step open and no task, while a's agent waits, was answered %+v: "+
			"want the resume task of b's step and no delivery id", answer)
	}
	if step, ok := taskStepOf(shimwire.Prompt{Message: answer.Task}); !ok || step.task != "b" || step.place != 1 || step.phase != string(phase.Implementing) {
		t.Fatalf("the ask of b's agent was answered %q (read as %+v, %t), want the task of b's first step, implementing", answer.Task, step, ok)
	}
	if waited := ask(waiter); waited.Task != "" || waited.DeliveryID != "" {
		t.Fatalf("the ask of a's agent, whose wait stands, was answered %+v, want nothing before the time it named", waited)
	}
	if !strings.Contains(r.logs.String(), `"rule":"D4"`) {
		t.Fatalf("the daemon's log holds no D4 receipt of the ask of b's agent")
	}
	keepsSlot("once both agents asked")
}
