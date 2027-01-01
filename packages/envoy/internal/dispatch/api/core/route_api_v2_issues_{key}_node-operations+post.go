package core

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/conversationnodes"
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

type NodeOperationWritten struct {
	Address  string `json:"address"`
	State    string `json:"state" enum:"proposed,settled,gone,live"`
	Revision string `json:"revision"`
}

type NodeOperationsWritten struct {
	Nodes []NodeOperationWritten `json:"nodes" nullable:"false"`
}

// PointIssue names the issue of a recovery point, so that its key stands in the issue's project.
type PointIssue struct {
	Key string `json:"key"`
}

// NodeOperationsRecovery is the answer of a write of an issue's nodes, kept for a repeat of it.
type NodeOperationsRecovery struct {
	Issue  PointIssue            `json:"issue"`
	Answer NodeOperationsWritten `json:"answer"`
}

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
