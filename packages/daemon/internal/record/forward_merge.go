package record

// ForwardRead is the read in Git of a head pushed to the pull request of an issue in merging
// (MergeForward.Read): OldHead is the head before the push, Head the head the push left, and
// State what Git showed, "" while the read is pending (ForwardMergeRead), ForwardClean where the
// head is a clean forward merge of OldHead and a commit of the default branch, and
// ForwardNeedsReview for any other head and for a read that failed.
//
// It names its own two heads, rather than reading them from the merge forward that holds it,
// because a head pushed with no merge forward asked is read too: the read is then the record's
// only member (MergeForward.Asks), and a read that left the record's Head and Landed as they
// stood keeps every reader of the ask and of its landing answering as before the read.
type ForwardRead struct {
	OldHead string `json:"oldHead"`
	Head    string `json:"head"`
	State   string `json:"state,omitempty"`
}

// The states of a ForwardRead that Git decided.
const (
	ForwardClean       = "clean"
	ForwardNeedsReview = "review"
)

// ForwardMergeRead asks the outbox to read in Git, outside the fact's transaction, whether Head,
// the head of the pull request Number of the row's issue, is a clean forward merge over OldHead,
// the head before it (the daemon's forwardMergeRead). The fact it applies
// (intake.ForwardMergeComputed) names the same pull request and heads, and both the read and the
// fact act only while the record's read is of those heads.
type ForwardMergeRead struct {
	Number  int    `json:"number"`
	OldHead string `json:"oldHead"`
	Head    string `json:"head"`
}

func (ForwardMergeRead) OutboxKind() OutboxKind { return OutboxKindForwardMergeRead }
