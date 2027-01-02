package issuekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type NodeStateWritten struct {
	Node     graphkit.ReasoningEnd `json:"node"`
	Previous string                `json:"previous" enum:"live,gone,proposed,settled,overtaken"`
}

func (written *NodeStateWritten) Nodes() (live, gone []string) {
	if written.Node.State == graphstore.StateGone {
		return nil, []string{written.Node.Address}
	}
	return []string{written.Node.Address}, nil
}

// written (writeNodeState, refuseDeletedStandingDocument), as the pointer route's write out of
