// The whole-daemon test that the plugin's ask for its agent's task answers a phase worker whose
// issue gave its admission slot back for another worker's declared wait, on the tasks rig
// (tasksRig, tasks_rig_test.go).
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

// R42 of dispatch://INFRA-3570, in the scenario of its check v-silence-sweep: two steps of one
// issue, each with its own task and agent; the first agent declares a wait of two hours; the second
// agent's first turn carried no task text, so it sits between turns without its task while the
// daemon records its open step. The first agent's wait gives the whole issue's admission slot back
// (blockers.waitsOf reads a declared wait by issue, admit.releaseSlotsForWaits marks the release),
// and the second agent's plugin then asks the daemon for its task (POST /legion/v1/claims/task).
// The daemon answers it the resume task of its own step (D4), with no delivery id: the answer
// writes no start row, holds no slot and starts no attempt, so the release does not stand in its
// way. The agent that declared the wait is answered nothing while its wait stands (D2).
//
// The agent of b confirms the delivery of its first task (agent_start names it) and ends the turn
// without working it, as a turn whose input lost the task's text leaves the daemon's record: the
// daemon holds b's step open and its claim idle, with no task pending.
//
// It fails on the release before this one, where PhaseWorkerTask answered nothing for any worker of
// an issue released for a wait (workflow/claim_task.go: `issue.ReleasedForWaitAt != nil`), so the
// route answered D6 with no task and b never learned its task; a single-node run of the check saw
// the same answer (twice, five minutes apart) for the agent whose first task the staging seam
// withheld.
func TestTheAskOfAWorkerWithNoTaskIsAnsweredWhileAnotherWorkerOfItsIssueWaits(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(implementerTesterReviewer)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	waiter, asker := starts["a"].agent, starts["b"].agent

	released := func() bool {
		var marked bool
		err := r.st.Pool().QueryRow(context.Background(),
			`select released_for_wait_at is not null and not exists (select 1 from slots where issue = $1) from issues where key = $1`,
			r.key).Scan(&marked)
		return err == nil && marked
	}
	blocker := createUnhandedIssue(t, r.dispatch.base, r.cfg.Project, "An unfinished prerequisite")
	var started, linked createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{"status": "in_progress"}, http.StatusOK, &started)
	r.relayIssueEvent(blocker, "in_progress", "issue.updated", started)
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{"blocked_by": []string{blocker}}, http.StatusOK, &linked)
	r.relayIssueEvent(r.key, "in_progress", "issue.updated", linked)
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, released) {
		t.Fatalf("%s still holds its admission slot after the link to %s, want it given back for the blocker\n%s", r.key, blocker, r.diagnose())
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

	testwait.Until(t, "the retirement of b's first delivery", func() (int, bool) {
		var pending int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from pending_task_deliveries where claim_token = $1`,
			string(asker.token)).Scan(&pending); err != nil {
			t.Fatalf("read b's pending deliveries: %v", err)
		}
		return pending, pending == 0
	})
	if !released() {
		t.Fatalf("%s took a slot while %s still blocks it", r.key, blocker)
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
		t.Fatalf("the ask of b's agent, idle with its step open and no task, while a waits and %s holds no slot, was answered %+v: "+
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
