package record

import "github.com/sjawhar/legion/daemon/internal/dispatch"

// ForwardRead is the newest head observed in merging and its one Dispatch answer. Answer is nil
// while pending. It lives beside an existing merge-forward ask, or alone in a container that
// asks nothing (MergeForward.Asks). Neither pending nor answered reads change that ask.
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
