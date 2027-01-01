// Package projects holds the public JSON shapes of Dispatch's projects.
package projects

// Patch is the part of a change of a project that Legion's daemon sends, without the member actor,
// which names its writer.
type Patch struct {
	// kept for one release: steps-write-admits
	GatedSteps *[]string `json:"gated_steps,omitempty" nullable:"true" enum:"decisions,criteria,spec"`
}
