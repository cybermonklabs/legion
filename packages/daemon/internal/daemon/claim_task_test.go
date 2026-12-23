package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// claimTaskAnswer is the body POST /legion/v1/claims/task answers, read strictly.
type claimTaskAnswer struct {
	Task       string `json:"task"`
	DeliveryID string `json:"deliveryId,omitempty"`
}

// registerSecret registers the claim of issue's role again on the session it records, issuing it
// secret, as the agent's own registration does, so the claim routes authenticate that session by
// it. The claim keeps its state.
func (r *fleetRig) registerSecret(issue string, role claim.Role, secret string) {
	r.t.Helper()
	c := r.claimOf(issue, role)
	hash := sha256.Sum256([]byte(secret))
	r.handle(issue, role, supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: c.Session,
		SessionFile: c.SessionFile, CapabilityHash: hash[:], PluginContract: api.DaemonAPIVersion()})
}

// askTask is the plugin of issue's role asking the daemon's own route for its agent's task, as
// that claim's session with secret: the status, and the answer where the status is 200. carried,
// where not empty, is the plugin's word that the text of the answer naming that delivery started
// its agent's turn (the request's `carried`), which asks for no task.
func (r *fleetRig) askTask(issue string, role claim.Role, secret, carried string) (int, claimTaskAnswer) {
	r.t.Helper()
	c := r.claimOf(issue, role)
	request := map[string]string{"claimToken": string(c.Token), "sessionId": c.Session, "secret": secret}
	if carried != "" {
		request["carried"] = carried
	}
	body, err := json.Marshal(request)
	if err != nil {
		r.t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	r.api.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/task", bytes.NewReader(body)))
	var answer claimTaskAnswer
	if recorder.Code == http.StatusOK {
		decoder := json.NewDecoder(recorder.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&answer); err != nil {
			r.t.Fatalf("decode the task answer: %v", err)
		}
	}
	return recorder.Code, answer
}

// The daemon's prompt of a phase worker's first task is acknowledged and no turn takes it, the
// delivery dropped: the claim sits between turns holding the task (dispatch://INFRA-3570, R42 of
// its spec). Its plugin asks the daemon for the agent's task, and the daemon answers from its
// record: the text its prompt carried, with that delivery's id. The worker's turn on it, which its
// plugin starts and says carries that delivery's text, and which names no prompt, takes the task,
// completes the phase through the
// daemon's own route, and ends with the task retired, and the daemon sends no second prompt of it,
// not even at the sweep's finding of the process alive, which sends a task left waiting.
//
// Its control (red-run.sh): the asked basis taken out of supervise (turnByAsk and the hold in
// sendPending), under which the sweep's finding sends the task a second time and the turn's end
// leaves the task held for a prompt result that never comes.
func TestADroppedFirstTaskIsAnsweredToItsPluginAndPromptedOnce(t *testing.T) {
	t.Parallel()
	issue, role := fleetIssueB, claim.RolePlanner
	rig := newFleetRig(t,
		fleetIssue{key: issue, phase: phase.Planning, pod: fleetPodB, roles: []claim.Role{claim.RoleArchitect, role}})
	token := rig.token(issue, role)
	const secret = "the planner's secret"
	rig.registerSecret(issue, role, secret)

	const task = "outbox:1"
	rig.handle(issue, role, supervise.RequestDeliver{Claim: token, Task: "Plan " + issue + ".", ID: task, Phase: phase.Planning, Generation: 1})
	rig.sent(issue, role)
	sent := rig.prompts(issue, role)
	if len(sent) != 1 || sent[0].DeliveryID != task {
		t.Fatalf("the daemon sent the planner %+v, want the one prompt of %s", sent, task)
	}
	if fired := rig.clock.fireKind(supervise.TimerTurn); fired != 1 {
		t.Fatalf("fired %d waits for the prompt's turn, want the one its acknowledgement armed", fired)
	}
	if c := rig.claimOf(issue, role); c.Pending == nil || c.Pending.ID != task || !c.Pending.ConfirmedAt.IsZero() || c.State != supervise.StateReady {
		t.Fatalf("the planner after the wait for its turn ran out = %s holding %+v, want ready, %s pending, unconfirmed", c.State, c.Pending, task)
	}

	status, answer := rig.askTask(issue, role, secret, "")
	if status != http.StatusOK || answer.Task != sent[0].Message || answer.DeliveryID != task {
		t.Fatalf("claims/task = %d %+v, want 200 with the text the prompt carried, %q, and the delivery %s", status, answer, sent[0].Message, task)
	}

	rig.handle(issue, role, aliveObservation(rig.machineOf(issue, role)))
	rig.sent(issue, role)
	if got := rig.prompts(issue, role); len(got) != 1 {
		t.Fatalf("the daemon sent the planner %+v by the sweep's finding after the answer, want the first prompt alone", got)
	}

	if status, carried := rig.askTask(issue, role, secret, task); status != http.StatusOK || carried != (claimTaskAnswer{}) {
		t.Fatalf("the carried word = %d %+v, want 200 and no task", status, carried)
	}
	rig.handle(issue, role, supervise.StreamTurnStart{Claim: token})
	if c := rig.claimOf(issue, role); c.Pending == nil || c.Pending.ID != task || c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the turn the plugin started left the planner holding %+v, want %s confirmed by it", c.Pending, task)
	}
	if status, body := rig.complete(issue, role, "planned"); status != http.StatusOK {
		t.Fatalf("the planner's completion in that turn = %d %s, want 200", status, body)
	}
	if moved := readIssue(t, rig.pool, issue); moved == nil || moved.Phase != phase.Implementing {
		t.Fatalf("%s after the planner's completion = %+v, want it moved on to implementing", issue, moved)
	}
	rig.handle(issue, role, supervise.StreamTurnEnd{Claim: token})
	if c := rig.claimOf(issue, role); c.Pending != nil || c.State == supervise.StateWorking {
		t.Fatalf("the planner once its turn ended = %s holding %+v, want the task retired at the turn's end", c.State, c.Pending)
	}
	rig.sent(issue, role)
	if got := rig.prompts(issue, role); len(got) != 1 {
		t.Fatalf("the daemon sent the planner %+v by the end of its turn, want the first prompt alone", got)
	}
}
