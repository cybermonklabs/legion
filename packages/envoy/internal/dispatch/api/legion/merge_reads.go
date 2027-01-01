package legion

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// IssueChange is one write that can change what a merge waits for: of an issue's design gate, of its
// plan, or of a run of its acceptance.
type IssueChange struct {
	ID        int64     `json:"id,omitempty" description:"For design_gate_changes."`
	Node      string    `json:"node,omitempty" description:"For workflow_changes."`
	Kind      string    `json:"kind,omitempty" enum:"plan,acceptance" description:"For workflow_changes."`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

// MergeReads is the cases of GET /api/internal/merges that this package answers, by their kind.
func MergeReads(s *core.Server) core.Cases {
	return core.Cases{
		"design_gate_changes": {Entry: designGateChangesRow(s)},
		"workflow_changes":    {Entry: workflowChangesRow(s)},
	}
}
