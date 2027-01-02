// Package issuechanges holds the types of the changes of issues that Dispatch lists by day.
package issuechanges

import "time"

// DesignGateChangeV2 is one change of an issue's design-gate record.
type DesignGateChangeV2 struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

// WorkflowChangeV2 is one write of an issue's plan or of a run of its acceptance step.
type WorkflowChangeV2 struct {
	Node      string    `json:"node"`
	Kind      string    `json:"kind" enum:"plan,acceptance"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}
