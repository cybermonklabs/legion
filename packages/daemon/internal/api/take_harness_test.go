package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
)

func enableTake(h *harness) {
	values := supervisetest.NewTaskValues()
	h.supervisor.deps.TaskTakeContract = entryNumber(taskTakeContract)
	h.supervisor.deps.TaskValues = values
	h.supervisor.deps.Timeouts.Take = 5 * time.Minute
	h.supervisor.deps.Timeouts.TurnStart = 25 * time.Minute
}

func newTakeHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	enableTake(h)
	return h
}

type takeClaim struct {
	token                 claim.Token
	boot, session, secret string
	generation            uint64
}

func (c takeClaim) agent() claim.AgentCaller {
	return claim.AgentCaller{ClaimToken: c.token, SessionID: c.session, Secret: c.secret}
}

func (c takeClaim) byBoot() claim.BootCaller { return claim.BootCaller{BootToken: c.boot} }

func (h *harness) readyClaim(issue string, role claim.Role) takeClaim {
	h.t.Helper()
	token, boot := h.launch(issue, role)
	return h.readyTake(token, boot, "ses_"+string(role)+"_"+issue)
}

func (h *harness) readyTake(token claim.Token, boot, session string) takeClaim {
	h.t.Helper()
	registered := h.registered(boot, session)
	c := takeClaim{token: token, boot: boot, session: session, secret: registered.Secret, generation: registered.Generation}
	h.takeReady(c)
	return c
}

func (h *harness) takeReady(c takeClaim) {
	h.t.Helper()
	if rr := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Generation: c.generation,
	}, nil); rr.Code != http.StatusNoContent {
		h.t.Fatalf("ready %s = %d: %s", c.token, rr.Code, rr.Body)
	}
}

func (h *harness) taskValues() *supervisetest.TaskValues {
	return h.supervisor.deps.TaskValues.(*supervisetest.TaskValues)
}

func (h *harness) machine(token claim.Token) *supervise.Machine {
	h.t.Helper()
	m, ok := h.supervisor.Machine(token)
	if !ok {
		h.t.Fatalf("no machine for %s", token)
	}
	return m
}

func (h *harness) deliverTask(req supervise.RequestDeliver) claim.TaskValue {
	h.t.Helper()
	if err := h.machine(req.Claim).Handle(h.ctx, req); err != nil {
		h.t.Fatalf("deliver: %v", err)
	}
	v, ok := h.taskValues().Value(req.Claim)
	if !ok {
		h.t.Fatalf("no value written for %s", req.Claim)
	}
	return claim.TaskValue{Number: v.Number, Epoch: v.Epoch, Revision: v.Revision}
}

func takeOf(c takeClaim, v claim.TaskValue) claim.TakeRequest {
	return claim.TakeRequest{AgentCaller: c.agent(), Generation: c.generation, Number: v.Number, Epoch: v.Epoch, Revision: v.Revision}
}

func (h *harness) postTake(req claim.TakeRequest) (*httptest.ResponseRecorder, claim.TakeResponse) {
	h.t.Helper()
	rr := h.request(http.MethodPost, "/legion/v1/claims/take", req, nil)
	var answer claim.TakeResponse
	if rr.Code == http.StatusOK {
		decodeInto(h.t, rr, &answer)
	}
	return rr, answer
}

func (h *harness) postTask(req claim.TaskRequest) (*httptest.ResponseRecorder, claim.TaskResponse) {
	h.t.Helper()
	rr := h.request(http.MethodPost, "/legion/v1/claims/task", req, nil)
	var answer claim.TaskResponse
	if rr.Code == http.StatusOK {
		decodeInto(h.t, rr, &answer)
	}
	return rr, answer
}

func wantTake(t *testing.T, rr *httptest.ResponseRecorder, got, want claim.TakeResponse) {
	t.Helper()
	if rr.Code != http.StatusOK || got != want {
		t.Fatalf("take = %d %+v (%s), want 200 %+v", rr.Code, got, rr.Body, want)
	}
}

func wantAccepted(t *testing.T, rr *httptest.ResponseRecorder, got claim.TakeResponse, text string) {
	t.Helper()
	wantTake(t, rr, got, claim.TakeResponse{Outcome: string(supervise.TakeOutcomeAccepted), Text: text})
}

func (h *harness) startAndEndTurn(token claim.Token) {
	h.t.Helper()
	for _, ev := range []supervise.Event{supervise.StreamTurnStart{Claim: token}, supervise.StreamTurnEnd{Claim: token}} {
		if err := h.machine(token).Handle(h.ctx, ev); err != nil {
			h.t.Fatalf("%T: %v", ev, err)
		}
	}
}

func takePending(t *testing.T, m *supervise.Machine) supervise.TakeAnswer {
	t.Helper()
	c := m.Claim()
	current, err := m.CurrentTask(t.Context())
	if err != nil || current.Value == nil {
		t.Fatalf("read %s's task: %+v, %v", c.Token, current, err)
	}
	answer, err := m.Take(t.Context(), supervise.RequestTake{Claim: c.Token, Generation: c.Generation,
		Session: c.Session, Number: current.Value.Number, Revision: supervise.TaskRevision{Epoch: current.Value.Epoch, Revision: current.Value.Revision}})
	if err != nil {
		t.Fatalf("take %s's task: %v", c.Token, err)
	}
	return answer
}

func acceptTake(t *testing.T, m *supervise.Machine) {
	t.Helper()
	if answer := takePending(t, m); answer.Outcome != supervise.TakeOutcomeAccepted {
		t.Fatalf("take = %+v, want accepted", answer)
	}
}

func finishTurn(t *testing.T, m *supervise.Machine) {
	t.Helper()
	c := m.Claim()
	if err := m.Handle(t.Context(), supervise.StreamTurnEnd{Claim: c.Token}); err != nil {
		t.Fatal(err)
	}
	if c.Pending == nil {
		t.Fatalf("no pending task for %s", c.Token)
	}
	if err := m.Handle(t.Context(), supervise.RequestTurnOutcome{Claim: c.Token, Generation: c.Generation, Sequence: 1, Task: c.Pending.Number}); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) takesTurnEndsWithItsReportToCome(c takeClaim) claim.TaskValue {
	h.t.Helper()
	value := h.deliverTask(supervise.RequestDeliver{Claim: c.token, Task: "the task"})
	rr, answer := h.postTake(takeOf(c, value))
	wantAccepted(h.t, rr, answer, "the task")
	h.startAndEndTurn(c.token)
	if stored := h.stored(c.token); stored.State != supervise.StateIdle || stored.Pending == nil || stored.Pending.Number != value.Number {
		h.t.Fatalf("after the turn %s is %s holding %+v, want idle holding task %d", c.token, stored.State, stored.Pending, value.Number)
	}
	return value
}
