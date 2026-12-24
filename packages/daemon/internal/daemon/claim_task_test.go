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

type claimTaskAnswer struct {
	Task       string `json:"task"`
	DeliveryID string `json:"deliveryId,omitempty"`
}

func (r *fleetRig) registerSecret(issue string, role claim.Role, secret string) {
	r.t.Helper()
	c := r.claimOf(issue, role)
	hash := sha256.Sum256([]byte(secret))
	r.handle(issue, role, supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: c.Session,
		SessionFile: c.SessionFile, CapabilityHash: hash[:], PluginContract: api.DaemonAPIVersion()})
}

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

// The planner's first task is stored by Envoy, but no turn takes its card before the
// daemon's wait expires. The plugin recovers the same task and delivery ID (R42 of
// dispatch://INFRA-3570). Its turn carries the answer, completes the phase and retires
// the task, without another Envoy message even when the sweep finds the process alive.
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
	sent := rig.published(issue, role)
	if len(sent) != 1 || sent[0].DeliveryID != task || sent[0].EventID == "" || sent[0].DedupeKey == "" {
		t.Fatalf("the daemon published %+v, want one stored Envoy card for %s", sent, task)
	}
	first := sent[0]
	if c := rig.claimOf(issue, role); c.Pending == nil || c.Pending.EventID != first.EventID ||
		c.Pending.PublishedGeneration != c.Generation || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the planner holds %+v, want a current-generation publication of card %s, not yet taken", c.Pending, first.EventID)
	}
	if status, early := rig.askTask(issue, role, secret, ""); status != http.StatusOK || early != (claimTaskAnswer{}) {
		t.Fatalf("claims/task while card %s can still arrive = %d %+v, want 200 and no task", first.EventID, status, early)
	}
	if fired := rig.clock.fireKind(supervise.TimerTurn); fired != 1 {
		t.Fatalf("fired %d waits for a card take, want the one armed by publication of %s", fired, first.EventID)
	}
	rig.sent(issue, role)
	if c := rig.claimOf(issue, role); c.Pending == nil || c.Pending.ID != task || !c.Pending.ConfirmedAt.IsZero() || c.State != supervise.StateReady {
		t.Fatalf("the planner after the wait for the card's take ran out = %s holding %+v, want ready, %s pending, unconfirmed", c.State, c.Pending, task)
	}
	afterMiss := rig.published(issue, role)
	for _, repeat := range afterMiss[1:] {
		if repeat.EventID != "" || repeat.DeliveryID != task || repeat.DedupeKey != first.DedupeKey || repeat.Holder != first.Holder {
			t.Fatalf("publication after the missed take = %+v, want only repeats of card %s under key %q", repeat, first.EventID, first.DedupeKey)
		}
	}

	status, answer := rig.askTask(issue, role, secret, "")
	if status != http.StatusOK || answer.Task != first.Message || answer.DeliveryID != task {
		t.Fatalf("claims/task = %d %+v, want 200 with the text card %s carried, %q, and the delivery %s", status, answer, first.EventID, first.Message, task)
	}

	rig.handle(issue, role, aliveObservation(rig.machineOf(issue, role)))
	rig.sent(issue, role)
	if got := rig.published(issue, role); len(got) != len(afterMiss) {
		t.Fatalf("the sweep caused another publication after the answer: before %+v, after %+v", afterMiss, got)
	}

	if status, carried := rig.askTask(issue, role, secret, task); status != http.StatusOK || carried != (claimTaskAnswer{}) {
		t.Fatalf("the carried word = %d %+v, want 200 and no task", status, carried)
	}
	rig.handle(issue, role, supervise.StreamTurnStart{Claim: token})
	if c := rig.claimOf(issue, role); c.Pending == nil || c.Pending.ID != task || c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the turn the plugin started left the planner holding %+v, want %s confirmed by it", c.Pending, task)
	}
	if status, confirmed := rig.askTask(issue, role, secret, ""); status != http.StatusOK || confirmed != (claimTaskAnswer{}) {
		t.Fatalf("claims/task after the delivery was confirmed = %d %+v, want 200 and no task", status, confirmed)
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
	if got := rig.published(issue, role); len(got) != len(afterMiss) {
		t.Fatalf("the recovered turn caused another publication: before %+v, after %+v", afterMiss, got)
	}
}
