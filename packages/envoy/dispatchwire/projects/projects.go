// Package projects holds the public JSON shapes of Dispatch's projects.
package projects

import "time"

// Patch is the part of a change of a project that Legion's daemon sends, without the member actor,
// which names its writer.
type Patch struct {
	// kept for one release: steps-write-admits
	GatedSteps *[]string `json:"gated_steps,omitempty" nullable:"true" enum:"decisions,criteria,spec"`
}

// ProjectV2 is one row of the list of projects. Its default repository is the one that an issue of the
// project resolves to when no issue names one.
type ProjectV2 struct {
	Key               string    `json:"key"`
	Name              string    `json:"name"`
	OpenAsks          int       `json:"open_asks"`
	GatedSteps        []string  `json:"gated_steps"`
	DefaultRepository *string   `json:"default_repository,omitempty"`
	ProvenSessions    bool      `json:"proven_sessions"`
	CreatedAt         time.Time `json:"created_at"`
	DefaultAssignee   *string   `json:"default_assignee,omitempty"`
}
