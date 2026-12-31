package issues

import "encoding/json"

// Patch is the part of a change of an issue that Legion's daemon sends, without the member actor,
// which names its writer.
type Patch struct {
	Status         *string   `json:"status,omitempty" nullable:"true" closedset:"issue_status"`
	LabelsAdd      *[]string `json:"labels_add,omitempty" nullable:"true"`
	ExpectedSeq    *int64    `json:"expected_sequence,omitempty" nullable:"true"`
	CheckAdmission bool      `json:"check_admission,omitempty"`
}

// DesignGatesPatch is the set of an issue's gated documents and whether its design gate is open,
// null where its daemon does not know. Dispatch tells a null DesignGatesOpen from an absent one.
type DesignGatesPatch struct {
	DesignGates     *[]DesignGate   `json:"design_gates,omitempty" nullable:"true"`
	DesignGatesOpen json.RawMessage `json:"design_gates_open,omitempty"`
}

// DesignGate is a document that gates a step of an issue's design.
type DesignGate struct {
	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec" required:"true"`
	ArtifactID string `json:"artifact_id" required:"true"`
	Holds      *bool  `json:"holds"`
}
