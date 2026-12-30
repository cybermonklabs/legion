package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type NodeChangedBody struct {
	Code            string `json:"code"`
	Error           string `json:"error"`
	Node            string `json:"node"`
	CurrentRevision string `json:"current_revision"`
}

type RequirementHasChecksBody struct {
	Code   string   `json:"code"`
	Error  string   `json:"error"`
	Checks []string `json:"checks" nullable:"false"`
}

func writeNodeRefusal(w http.ResponseWriter, r *http.Request, refusal *conversationnodes.Refusal) {
	switch refusal.Code {
	case apicode.NodeChanged:
		code, status := RefusalPair(r, refusal.Code)
		routing.WriteJSON(w, status, NodeChangedBody{Code: code, Error: refusal.Detail, Node: refusal.Node, CurrentRevision: refusal.CurrentRevision})
	case apicode.RequirementHasChecks:
		code, status := RefusalPair(r, refusal.Code)
		routing.WriteJSON(w, status, RequirementHasChecksBody{Code: code, Error: refusal.Detail, Checks: refusal.Checks})
	default:
		WriteError(w, r, refusal.Code, refusal.Detail)
	}
}
