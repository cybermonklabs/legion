package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const OperatorFlowHoldsRoute = "/legion/v1/operator/project/flow-holds"

type OperatorFlowHoldsRequest struct {
	Holds  *bool  `json:"holds"`
	Reason string `json:"reason"`
}

type FlowHoldsAnswer struct {
	Holds bool `json:"holds"`
}

func (s *server) operatorProjectFlowHolds(w http.ResponseWriter, r *http.Request) {
	var req OperatorFlowHoldsRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	if req.Holds == nil || strings.TrimSpace(req.Reason) == "" {
		s.writeFailure(w, r, http.StatusBadRequest, "FLOW_HOLDS_INVALID", "set holds to true or false and give a reason; nothing changed")
		return
	}
	if s.pool == nil || len(s.handlers) == 0 {
		s.writeFailure(w, r, http.StatusConflict, "FLOW_HOLDS_UNAVAILABLE", "this daemon runs no workflow and admits nothing; nothing changed")
		return
	}
	change := intake.FlowHoldsChanged{Holds: *req.Holds, By: store.PauseActor{Kind: store.PauseByOperator}, Reason: req.Reason, At: s.now().UTC()}
	if _, err := s.apply(r.Context(), "api", requestFactID(OperatorFlowHoldsRoute), change); err != nil {
		s.logRequestFailure(r, err, "api: the change of flow holds failed", "holds", change.Holds, "by", string(change.By.Kind), "by_session", change.By.Session)
		s.writeFailure(w, r, http.StatusInternalServerError, "FLOW_HOLDS_FAILED", "the change of flow holds failed: "+err.Error())
		return
	}
	s.writeAnswer(w, r, answerUnparsed, http.StatusOK, FlowHoldsAnswer{Holds: change.Holds})
}
