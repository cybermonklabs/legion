package legion

// LegionIssueState reports the live state that determines an issue's place in line.
type LegionIssueState struct {
	Phase       string                  `json:"phase"`
	WaitingLine *LegionIssueWaitingLine `json:"waiting_line"`
	BlockedBy   []string                `json:"blocked_by"`
}

// LegionIssueWaitingLine reports an issue's position in the part of a queue the caller can see.
type LegionIssueWaitingLine struct {
	Place  int `json:"place"`
	Length int `json:"length"`
}

// LegionReadState supplements the phase and queue with the daemon's remaining wait facts.
type LegionReadState struct {
	LegionIssueState
	PhaseSince string            `json:"phase_since"`
	Slot       *int              `json:"slot"`
	Roles      []LegionIssueRole `json:"roles,omitempty"`
	WaitingOn  *LegionIssueWait  `json:"waiting_on"`
}

// LegionIssueRole holds the reported state of a role on an issue.
type LegionIssueRole struct {
	State string `json:"state"`
}

// LegionIssueWait identifies what Legion is waiting for during a phase.
type LegionIssueWait struct {
	Kind string `json:"kind"`
	Ask  string `json:"ask,omitempty"`
}

// LegionIssueObservation holds the error from a failed daemon read.
type LegionIssueObservation struct {
	Error string `json:"error"`
}

// LegionIssueRead holds the live state read from Dispatch.
type LegionIssueRead struct {
	Configured bool                    `json:"configured"`
	State      *LegionReadState        `json:"state"`
	Read       *LegionIssueObservation `json:"read"`
}
