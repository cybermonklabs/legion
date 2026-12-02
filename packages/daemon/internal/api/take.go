package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// task reads the claim's current task value and its last finished task number.
func (s *server) task(w http.ResponseWriter, r *http.Request) {
	var req claim.TaskRequest
	if !s.readTaskBody(w, r, &req) {
		return
	}
	caller, _ := req.Caller()
	token, m, ok := s.taskCaller(w, r, "task read", caller, req.Generation)
	if !ok {
		return
	}
	current, err := m.CurrentTask(r.Context())
	if err != nil {
		s.logRequestFailure(r, err, "api: read a claim's task value", "claim", token)
		s.writeFailure(w, r, http.StatusInternalServerError, "TASK_VALUE_UNAVAILABLE", "task read failed: the daemon could not read the task bucket")
		return
	}
	s.writeAnswer(w, r, AnswerTask, http.StatusOK, taskResponseOf(current))
}

func taskResponseOf(current supervise.CurrentTask) claim.TaskResponse {
	return claim.TaskResponse{Task: (*claim.TaskValue)(current.Value), Finished: current.Finished}
}

// taskSeen records the revision the worker saw, whether or not its host is idle.
func (s *server) taskSeen(w http.ResponseWriter, r *http.Request) {
	var req claim.TaskSeenRequest
	if !s.readTaskBody(w, r, &req) {
		return
	}
	caller, _ := req.Caller()
	token, m, ok := s.taskCaller(w, r, "seen report", caller, req.Generation)
	if !ok {
		return
	}
	ctx, decided := s.decision(r, token)
	defer decided()
	if err := m.Handle(ctx, supervise.RequestTaskSeen{
		Claim: token, Generation: req.Generation, Session: callerSession(caller, m),
		Number: req.Number, Revision: supervise.TaskRevision{Epoch: req.Epoch, Revision: req.Revision},
	}); err != nil {
		s.taskRefusal(w, r, "seen report", token, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// take asks the machine to accept the task its worker saw. A decision that failed after
// making an answer still serves that answer; the machine logs the later failure.
func (s *server) take(w http.ResponseWriter, r *http.Request) {
	var req claim.TakeRequest
	if !s.readTaskBody(w, r, &req) {
		return
	}
	caller, _ := req.Caller()
	token, m, ok := s.taskCaller(w, r, "take", caller, req.Generation)
	if !ok {
		return
	}
	ctx, decided := s.decision(r, token)
	defer decided()
	answer, err := m.Take(ctx, supervise.RequestTake{
		Claim: token, Generation: req.Generation, Session: callerSession(caller, m),
		Number: req.Number, Revision: supervise.TaskRevision{Epoch: req.Epoch, Revision: req.Revision},
	})
	if answer.Outcome == "" {
		s.taskRefusal(w, r, "take", token, err)
		return
	}
	s.writeAnswer(w, r, AnswerTake, http.StatusOK, claim.TakeResponse{Outcome: string(answer.Outcome), Text: answer.Text, Hold: answer.Hold})
}

// The agent names its session. The boot form was already held to the right launch, so use
// that launch's session for the machine's fence, which still checks the generation.
func callerSession(caller claim.Caller, m *supervise.Machine) string {
	if agent, ok := caller.(claim.AgentCaller); ok {
		return agent.SessionID
	}
	return m.Published().Session
}

// Task routes leave staleness to the machine: it refuses a take with a named hold, but can
// still read a value or record a seen report. Every daemon refusal carries a code to distinguish
// it from a proxy's retryable 502, 503 or 504.
func (s *server) taskCaller(w http.ResponseWriter, r *http.Request, request string, caller claim.Caller, generation uint64) (claim.Token, *supervise.Machine, bool) {
	if generation == 0 {
		s.writeFailure(w, r, http.StatusBadRequest, "MISSING_FIELD", "generation is required")
		return "", nil, false
	}
	token, m, refusal := s.claimCaller(r, request, caller, generation)
	if refusal != nil {
		s.writeFailure(w, r, refusal.status, refusal.code, refusal.message)
		return "", nil, false
	}
	return token, m, true
}

func (s *server) readTaskBody(w http.ResponseWriter, r *http.Request, into any) bool {
	if _, err := decodeJSON(w, r, into, true); err != nil {
		s.log.Warn("api: refused an undecodable request body", "route", r.URL.Path, "error", err)
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_BODY", "invalid request body: "+err.Error())
		return false
	}
	return true
}

func (s *server) taskRefusal(w http.ResponseWriter, r *http.Request, request string, token claim.Token, err error) {
	var refusal claim.Refusal
	if errors.As(err, &refusal) {
		s.log.Info("api: refused a claim request", "request", request, "claim", token, "reason", err)
		s.writeFailure(w, r, refusal.Status, refusalCode(refusal), refusal.Message)
		return
	}
	var refused *supervise.RefusedError
	if errors.As(err, &refused) {
		s.writeFailure(w, r, http.StatusConflict, "CLAIM_STATE_REFUSED", refused.Error())
		return
	}
	s.logFailure("api: a claim request failed", "request", request, "claim", token, "error", err)
	s.writeFailure(w, r, http.StatusInternalServerError, "CLAIM_WRITE_FAILED", request+" failed: the daemon could not record it")
}
