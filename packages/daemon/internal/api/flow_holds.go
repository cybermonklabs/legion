package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const ProjectFlowHoldsRoute = "/legion/v1/project/flow-holds"
const OperatorFlowHoldsRoute = "/legion/v1/operator/project/flow-holds"

type OperatorFlowHoldsRequest struct {
	Holds  *bool  `json:"holds"`
	Reason string `json:"reason"`
}

type ProjectFlowHoldsRequest struct {
	OperatorFlowHoldsRequest
	GrantID string `json:"grantId"`
}

type FlowHoldsAnswer struct {
	Holds bool `json:"holds"`
}

func (s *server) projectFlowHolds(w http.ResponseWriter, r *http.Request) {
	var req ProjectFlowHoldsRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if by, ok := s.controllerActor(w, r, req.GrantID, "changing flow holds requires a controller grant"); ok {
		s.changeFlowHolds(w, r, AnswerFlowHolds, ProjectFlowHoldsRoute, req.OperatorFlowHoldsRequest, by)
	}
}

func (s *server) operatorProjectFlowHolds(w http.ResponseWriter, r *http.Request) {
	var req OperatorFlowHoldsRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	s.changeFlowHolds(w, r, answerUnparsed, OperatorFlowHoldsRoute, req, store.PauseActor{Kind: store.PauseByOperator})
}

func (s *server) changeFlowHolds(w http.ResponseWriter, r *http.Request, answer AnswerID, route string, req OperatorFlowHoldsRequest, by store.PauseActor) {
	if req.Holds == nil || strings.TrimSpace(req.Reason) == "" {
		s.writeFailure(w, r, http.StatusBadRequest, "FLOW_HOLDS_INVALID", "set holds to true or false and give a reason; nothing changed")
		return
	}
	if s.pool == nil || len(s.handlers) == 0 {
		s.writeFailure(w, r, http.StatusConflict, "FLOW_HOLDS_UNAVAILABLE", "this daemon runs no workflow and admits nothing; nothing changed")
		return
	}
	change := intake.FlowHoldsChanged{Holds: *req.Holds, By: by, Reason: req.Reason, At: s.now().UTC()}
	if _, err := s.apply(r.Context(), "api", requestFactID(route), change); err != nil {
		s.logRequestFailure(r, err, "api: the change of flow holds failed", "holds", change.Holds, "by", string(change.By.Kind), "by_session", change.By.Session)
		s.writeFailure(w, r, http.StatusInternalServerError, "FLOW_HOLDS_FAILED", "the change of flow holds failed: "+err.Error())
		return
	}
	s.writeAnswer(w, r, answer, http.StatusOK, FlowHoldsAnswer{Holds: change.Holds})
}
