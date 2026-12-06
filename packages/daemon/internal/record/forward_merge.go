package record

// ForwardRead is the decision for MergeForward.Landed in merging. Empty State
// means the external Git read is pending. Approval names the registered reviewer
// session that approved this exact head, not a review round or a report.
type ForwardRead struct {
	State   string `json:"state,omitempty"`
	Session string `json:"session,omitempty"`
}

const (
	ForwardClean       = "clean"
	ForwardNeedsReview = "review"
	ForwardApproved    = "approved"
)

// ForwardMergeRead asks the outbox to compute Git evidence outside a transaction.
// OldHead and Head fence both its read and the returned fact.
type ForwardMergeRead struct {
	Number  int    `json:"number"`
	OldHead string `json:"oldHead"`
	Head    string `json:"head"`
}

func (ForwardMergeRead) OutboxKind() OutboxKind { return OutboxKindForwardMergeRead }
