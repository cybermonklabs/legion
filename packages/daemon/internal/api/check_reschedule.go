package api

import (
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

const (
	checkRescheduleRoute         = "/legion/v1/checks/reschedule"
	OperatorCheckRescheduleRoute = "/legion/v1/operator/checks/reschedule"
)

type OperatorCheckRescheduleRequest struct {
	Issue    string    `json:"issue"`
	OpenedAt time.Time `json:"openedAt"`
	Looks    *int      `json:"looks"`
	WakeAt   time.Time `json:"wakeAt"`
}

type CheckRescheduleRequest struct {
	GrantID string `json:"grantId"`
	OperatorCheckRescheduleRequest
}

type CheckRescheduleResponse struct {
	WakeAt time.Time `json:"wakeAt"`
}

func (s *server) controllerCheckReschedule(w http.ResponseWriter, r *http.Request) {
	var req CheckRescheduleRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if _, ok := s.controllerActor(w, r, req.GrantID, "rescheduling a production check requires a controller grant"); ok {
		s.rescheduleCheck(w, r, AnswerCheckReschedule, req.OperatorCheckRescheduleRequest)
	}
}

func (s *server) operatorCheckReschedule(w http.ResponseWriter, r *http.Request) {
	var req OperatorCheckRescheduleRequest
	if s.readBody(w, r, &req, nil) {
		s.rescheduleCheck(w, r, answerUnparsed, req)
	}
}

func (s *server) rescheduleCheck(w http.ResponseWriter, r *http.Request, answer AnswerID, req OperatorCheckRescheduleRequest) {
	if !claim.IsIssueKey(req.Issue) || req.OpenedAt.IsZero() || req.Looks == nil || *req.Looks < 0 || req.WakeAt.IsZero() {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_CHECK_RESCHEDULE",
			"give the issue key, the check's openedAt, its completed look count and the new wakeAt")
		return
	}
	if s.pool == nil || len(s.handlers) == 0 {
		s.writeFailure(w, r, http.StatusConflict, "CHECK_RESCHEDULE_UNAVAILABLE", "this daemon runs no workflow")
		return
	}
	wake := req.WakeAt.UTC().Truncate(time.Microsecond)
	result, err := s.apply(r.Context(), "api", requestFactID(r.URL.Path), intake.CheckWakeRescheduled{
		Issue: req.Issue, OpenedAt: req.OpenedAt.UTC(), Looks: *req.Looks, WakeAt: wake,
	})
	switch {
	case fault.SQLState(err) == "55P03":
		s.writeFailure(w, r, http.StatusConflict, "CHECK_WAKE_BUSY",
			"the check's scheduled wake is busy. Retry the same request shortly.")
	case err != nil:
		s.logRequestFailure(r, err, "api: reschedule the production check", "issue", req.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "CHECK_RESCHEDULE_FAILED", "the daemon could not reschedule the production check")
	case result.Refusal != nil:
		s.writeRefusal(w, r, result.Refusal)
	default:
		s.writeAnswer(w, r, answer, http.StatusOK, CheckRescheduleResponse{WakeAt: wake})
	}
}
