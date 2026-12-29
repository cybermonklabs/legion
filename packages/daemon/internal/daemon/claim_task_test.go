package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	status, body := rig.complete(issue, role, "planned")
	if status != http.StatusConflict || !strings.Contains(body, "HANDOFF_NO_RUN") || !strings.Contains(body, "this claim does not serve an imported launch") {
		t.Fatalf("the planner's positional completion in that turn = %d %s, want 409 HANDOFF_NO_RUN: its claim serves no imported launch", status, body)
	}
	if stood := readIssue(t, rig.pool, issue); stood == nil || stood.Phase != phase.Planning {
		t.Fatalf("%s after the refused completion = %+v, want it still planning: the refusal records nothing", issue, stood)
	}
	rig.handle(issue, role, supervise.StreamTurnEnd{Claim: token})
	if c := rig.claimOf(issue, role); c.State != supervise.StateIdle || c.Pending != nil {
		t.Fatalf("the planner once its turn ended = %s holding %+v, want it idle with %s retired: a delivery of no task launch ends with its settled turn", c.State, c.Pending, task)
	}
	if stored, found, err := rig.sup.store.ReadClaim(rig.ctx, token); err != nil || !found || stored.Pending != nil {
		t.Fatalf("the store after the planner's turn holds %+v (found %t, %v), want %s retired durably", stored.Pending, found, err, task)
	}
	rig.sent(issue, role)
	if got := rig.prompts(issue, role); len(got) != 1 {
		t.Fatalf("the daemon sent the planner %+v by the end of its turn, want the first prompt alone", got)
	}
}

type plannerLaunchRead struct {
	launch  claim.TaskLaunch
	session string
	proof   claim.TaskLaunchProof
}

type plannerLaunchAuthority struct {
	*fleetHandoffs
	dispatch.TaskWorkflowClient
	held  plannerLaunchRead
	reads []plannerLaunchRead
}

func (a *plannerLaunchAuthority) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	read := plannerLaunchRead{launch: launch, session: session, proof: proof}
	a.reads = append(a.reads, read)
	return read == a.held, nil
}

func (r *fleetRig) serveLaunchAuthority(authority *plannerLaunchAuthority) {
	r.t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: podUpdateProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	r.api = api.NewServer("127.0.0.1", 0, api.Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: r.sup, Project: podUpdateProject, DispatchProject: "LEGION", PluginRelaunchable: true,
		Pool: r.pool, Handlers: []intake.Handler{engine}, Completions: completionRunner(r.pool, engine), Record: r.records,
		Grants: r.grants, Log: quietLogger(),
		Dispatch: authority, Pause: retroLaunchPause{store: r.sup.store},
	}).Handler
}

func TestANativePlannerTaskIsHeldPastItsTurnAndPromptedOnce(t *testing.T) {
	t.Parallel()
	issue, role := fleetIssueB, claim.RolePlanner
	rig := newFleetRig(t,
		fleetIssue{key: issue, phase: phase.Planning, pod: fleetPodB, roles: []claim.Role{claim.RoleArchitect, role}})
	token := rig.token(issue, role)
	const secret = "the planner's secret"
	rig.registerSecret(issue, role, secret)

	const task, attempt = "plan", "3f6c1a52-9d47-4e18-b2a0-7c5e9d81f046"
	st := rig.sup.store
	take, err := st.ReserveTaskTake(rig.ctx, issue, task, 1)
	if err != nil {
		t.Fatalf("reserve the take of %s's %s task: %v", issue, task, err)
	}
	if err := st.RecordTaskTake(rig.ctx, take, attempt); err != nil {
		t.Fatalf("record Dispatch's grant of %s's %s task: %v", issue, task, err)
	}
	launch := claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}
	reserved, err := st.ReserveTaskLaunch(rig.ctx, launch, take.TeamRun, token)
	if err != nil || reserved.BindingID == "" {
		t.Fatalf("reserve the planner's launch %+v = binding %q, %v, want one", launch, reserved.BindingID, err)
	}
	held := rig.claimOf(issue, role)
	if err := st.BindTaskProcess(rig.ctx, reserved, held.Generation); err != nil {
		t.Fatalf("bind the planner's process %d to its launch: %v", held.Generation, err)
	}
	if err := st.RecordTaskSession(rig.ctx, reserved, held.Session); err != nil {
		t.Fatalf("record the planner's session %s on its launch: %v", held.Session, err)
	}
	if bound, err := store.TaskDeliveryHeld(rig.ctx, rig.pool, launch, reserved.TaskLaunchProof, token, held.Generation, held.Session); err != nil || !bound {
		t.Fatalf("the planner's process and session hold its launch = %t, %v, want held", bound, err)
	}
	authority := &plannerLaunchAuthority{fleetHandoffs: rig.handoffs,
		held: plannerLaunchRead{launch: launch, session: held.Session, proof: reserved.TaskLaunchProof}}
	rig.serveLaunchAuthority(authority)

	delivery := reserved.BindingID
	rig.handle(issue, role, supervise.RequestDeliver{Claim: token, ID: delivery, Task: "Plan " + issue + ".", PlanTask: task,
		TaskLaunch: &launch, TaskLaunchProof: reserved.TaskLaunchProof})
	rig.sent(issue, role)
	sent := rig.prompts(issue, role)
	if len(sent) != 1 || sent[0].DeliveryID != delivery {
		t.Fatalf("the daemon sent the planner %+v, want the one prompt of its launch's delivery %s", sent, delivery)
	}
	rig.handle(issue, role, supervise.StreamTurnStart{Claim: token, DeliveryID: delivery})
	if c := rig.claimOf(issue, role); c.Pending == nil || c.Pending.ID != delivery || c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the turn the prompt started left the planner holding %+v, want %s confirmed by it", c.Pending, delivery)
	}

	rig.handle(issue, role, supervise.StreamTurnEnd{Claim: token})
	if c := rig.claimOf(issue, role); c.State != supervise.StateIdle || c.Pending == nil || c.Pending.ID != delivery || c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the native planner once its turn ended = %s holding %+v, want it idle, %s still held as the task its launch took", c.State, c.Pending, delivery)
	}
	rig.handle(issue, role, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, SendID: sent[0].SendID, AgentInvoked: true})
	rig.sent(issue, role)
	if c := rig.claimOf(issue, role); c.State != supervise.StateIdle || c.Pending == nil || c.Pending.ID != delivery || !c.Pending.Ran ||
		c.Pending.TaskLaunch == nil || *c.Pending.TaskLaunch != launch || c.Pending.TaskLaunchProof != reserved.TaskLaunchProof {
		t.Fatalf("the native planner once its turn settled = %s holding %+v, want it idle, %s ran and still held by its bound launch", c.State, c.Pending, delivery)
	}
	if stored, found, err := st.ReadClaim(rig.ctx, token); err != nil || !found || stored.Pending == nil || stored.Pending.ID != delivery ||
		!stored.Pending.Ran || stored.Pending.TaskLaunch == nil || *stored.Pending.TaskLaunch != launch {
		t.Fatalf("the store after the native planner's turn holds %+v (found %t, %v), want %s ran and held durably", stored.Pending, found, err, delivery)
	}

	rig.handle(issue, role, aliveObservation(rig.machineOf(issue, role)))
	rig.sent(issue, role)
	if status, answer := rig.askTask(issue, role, secret, ""); status != http.StatusOK || answer != (claimTaskAnswer{}) {
		t.Fatalf("claims/task after the settled turn = %d %+v, want 200 and no task: %s ran", status, answer, delivery)
	}
	if len(authority.reads) != 1 || authority.reads[0] != authority.held {
		t.Fatalf("the daemon asked Dispatch %+v for the planner's delivery, want the one read of %+v", authority.reads, authority.held)
	}
	rig.sent(issue, role)
	if got := rig.prompts(issue, role); len(got) != 1 {
		t.Fatalf("the daemon sent the planner %+v by the end of its turn, want the first prompt alone", got)
	}
}
