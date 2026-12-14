package record

import "github.com/sjawhar/legion/daemon/internal/dispatch"

// ForwardRead is the newest read of whether the pull request's head adds only merges of the base
// forward to the head its review approved (PullRequest.ForwardRead), stored as
// pull_requests.forward_read, null for nil (migration 20261208190641). Answer is nil while the
// read is on its way. An answer that carries (dispatch.ForwardMergeAnswer.Carries) makes the
// approval stand at the head (classify's ApprovalStands); a pending read is a wait, and any other
// answer leaves the approval at its own head alone. Neither changes the merge-forward ask.
type ForwardRead struct {
	ForwardMergeRead
	Answer *dispatch.ForwardMergeAnswer `json:"answer,omitempty"`
}

// ForwardMergeRead asks the outbox for one bounded Dispatch read outside the fact transaction.
// From is the head the pull request's round approved (workflow's approvedHead), never inferred
// from a push's previous head, so a chain of merges of the base is one read from the approved
// head. ID names this read even if a later push returns to the same head. The remaining fields
// fence its generation, task, repository, PR, head and base branch at execution and fact
// application.
type ForwardMergeRead struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Task       string `json:"task"`
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	BaseBranch string `json:"baseBranch"`
	From       string `json:"from"`
	Head       string `json:"head"`
}

func (ForwardMergeRead) OutboxKind() OutboxKind { return OutboxKindForwardMergeRead }
