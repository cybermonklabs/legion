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

// LegionIssueRead holds the live state read from Dispatch.
type LegionIssueRead struct {
	State *LegionIssueState `json:"state"`
}
