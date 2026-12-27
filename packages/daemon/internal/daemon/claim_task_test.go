package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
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

func TestAWorkerWhoseWaitEndedIsGivenItsTaskWhileAnotherIssueHoldsTheSlot(t *testing.T) {
	t.Parallel()
	const secret, wait = "the implementer's secret", "wait-check"
	issue, role := vSilenceIssue, claim.RoleImplementer
	rig := newFleetRig(t,
		fleetIssue{key: fleetIssueB, phase: phase.Planning, pod: fleetPodB, roles: []claim.Role{claim.RoleArchitect, claim.RolePlanner}})
	engine := rig.daemonWorkflow()
	rig.seedQuietWorker(secret)
	run := rig.declareWaitOn(issue, role, wait, rig.clock.Now().Add(2*time.Hour))
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.ReleaseSlotForWait(ctx, tx, issue, rig.clock.Now())
	}); err != nil {
		t.Fatalf("give the slot of %s back for its implementer's wait: %v", issue, err)
	}
	if status, answer := rig.askTask(issue, role, secret, ""); status != http.StatusOK || answer != (claimTaskAnswer{}) {
		t.Fatalf("the implementer whose wait stands asked claims/task and was answered %d %+v, want 200 and no task before the time it named", status, answer)
	}

	rig.endWaitOn(run, wait)
	want := resumeTaskOf(t, rig.pool, engine, issue)
	status, answer := rig.askTask(issue, role, secret, "")
	if status != http.StatusOK || answer.Task == "" || answer.Task != want || answer.DeliveryID != "" {
		t.Fatalf("the implementer whose wait ended asked claims/task while %s holds no slot and was answered %d %+v, want 200 with its step's resume task %q and no delivery",
			issue, status, answer, want)
	}
	var released bool
	var holders []string
	if err := rig.pool.QueryRow(rig.ctx, `select released_for_wait_at is not null, array(select issue from slots order by issue) from issues where key = $1`,
		issue).Scan(&released, &holders); err != nil || !released || !slices.Equal(holders, []string{fleetIssueB}) {
		t.Fatalf("after the ask the slots are held by %v and %s's slot is released for its wait %t (%v), want it released and %s alone holding one: the premise of the ask",
			holders, issue, released, err, fleetIssueB)
	}
}
