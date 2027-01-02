package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
)

func writeNodeRefusal(w http.ResponseWriter, r *http.Request, refusal *conversationnodes.Refusal) {
	switch refusal.Code {
	case apicode.NodeChanged:
		WriteBody(w, r, refusal.Code, 0, func(name string) any {
			return NodeChangedBody{Code: name, Error: refusal.Detail, Node: refusal.Node, CurrentRevision: refusal.CurrentRevision}
		})
	case apicode.RequirementHasChecks:
		WriteBody(w, r, refusal.Code, 0, func(name string) any {
			return RequirementHasChecksBody{Code: name, Error: refusal.Detail, Checks: refusal.Checks}
		})
	default:
		WriteError(w, r, refusal.Code, refusal.Detail)
	}
}
