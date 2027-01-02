package core

// DecisionRecovery is what the answer of POST /answers is given from again: the decision that the request recorded, or the one that
// Stood when it came. It names the issue or the document that the decision belongs to, so that the key takes its project.
type DecisionRecovery struct {
	AnswerID   string      `json:"answer_id"`
	AskID      string      `json:"ask_id,omitempty"`
	Stood      bool        `json:"stood,omitempty"`
	Issue      *PointIssue `json:"issue,omitempty"`
	ArtifactID *string     `json:"artifact_id,omitempty"`
}
