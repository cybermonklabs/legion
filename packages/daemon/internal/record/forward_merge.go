package record

import "github.com/sjawhar/legion/daemon/internal/dispatch"

// ForwardRead is the newest head observed in merging and its one Dispatch answer
// (PullRequest.ForwardRead), stored as pull_requests.forward_read, null for nil
// (migration 20261208190641). Answer is nil while pending. Neither pending nor answered
// reads change the independent merge-forward ask.
type ForwardRead struct {
	ForwardMergeRead
	Answer *dispatch.ForwardMergeAnswer `json:"answer,omitempty"`
	Clean  bool                         `json:"clean,omitempty"`
}

// ForwardMergeRead asks the outbox for one bounded Dispatch read outside the fact transaction.
// From is the current reviewer row's approved head, never inferred from a push's previous head.
// An empty From still queues the observation, which the executor records as not read. ID names
// this observation even if a later push returns to the same head. The remaining fields fence its
// generation, task, repository, PR, head and base branch at execution and fact application.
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
