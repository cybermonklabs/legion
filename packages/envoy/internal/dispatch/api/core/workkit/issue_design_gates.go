package workkit

type IssueDesignGate struct {
	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec"`
	ArtifactID string `json:"artifact_id"`
	Holds      *bool  `json:"holds"`
}

// GatesOpen is the design_gates_open a request sent: whether the issue's gate is open, nil where
// its daemon does not know.
type GatesOpen struct {
	Open *bool `json:"-" dispatch:"private"`
}
