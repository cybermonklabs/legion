package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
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
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); err != nil || declared.Wait == nil {
		t.Fatalf("the answer to a's agent's declaration, %s, names no wait: %v", body, err)
	}
	waiter.endTurn()
	asker.endTurn()
	waiter.waitState(supervise.StateIdle)
	asker.waitState(supervise.StateIdle)

	judged := func() bool {
		return slices.ContainsFunc(loggedLines(t, r.logs.String(), "admission: pass"), func(line map[string]any) bool {
			began, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["began"]))
			return err == nil && began.After(declared.Wait.DeclaredAt)
		})
	}
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, judged) {
		t.Fatalf("no admission pass began after a's agent declared its wait at %s, so nothing judged %s's slot\n%s",
			declared.Wait.DeclaredAt, r.key, r.diagnose())
	}
	var kept bool
	if err := r.st.Pool().QueryRow(context.Background(),
		`select released_for_wait_at is null and exists (select 1 from slots where issue = $1) from issues where key = $1`,
		r.key).Scan(&kept); err != nil || !kept {
		t.Fatalf("%s gave its admission slot back for a's wait while b's step is open (%v), want it kept: the premise of this test\n%s",
			r.key, err, r.diagnose())
	}
	var pending int
	var pendingErr error
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool {
		pendingErr = r.st.Pool().QueryRow(context.Background(), `select count(*) from pending_task_deliveries where claim_token = $1`,
			string(asker.token)).Scan(&pending)
		return pendingErr == nil && pending == 0
	}) {
		t.Fatalf("b's claim holds %d pending deliveries (%v), want none: its first task's delivery was confirmed", pending, pendingErr)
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
		t.Fatalf("the ask of b's agent, idle with its step open and no task, while a's wait stands and %s keeps its slot, was answered %+v: "+
			"want the resume task of b's step and no delivery id", r.key, answer)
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
}
