package record

import "github.com/sjawhar/legion/daemon/internal/dispatch"

// ForwardRead is the newest read of whether the pull request's head adds only merges of the base
// to the approved head or a task's passed head. Answer is nil while the read is on its way.
// A carrying answer can preserve the approval or pass; another answer does not. Neither changes
// the merge-forward ask.
type ForwardRead struct {
	ForwardMergeRead
	Answer *dispatch.ForwardMergeAnswer `json:"answer,omitempty"`
}

// ForwardMergeRead asks the outbox for one bounded Dispatch read outside the fact transaction.
// From is the approved head or the passed head, never a push's previous head. Through is the
// passed head where the read starts from an earlier approved head that an answered read already
// carried to that passed head, so the one read judges both the approval and the pass (workflow's
// carryFrom, PassStandsAt): every commit From..Head that only merges the base includes every
// commit Through..Head. ID names this read even if a later push returns to the same head. The
// remaining fields fence its generation, task, repository, PR, head and base branch at execution
// and fact application.
type ForwardMergeRead struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Task       string `json:"task"`
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	BaseBranch string `json:"baseBranch"`
	From       string `json:"from"`
	Through    string `json:"through,omitempty"`
	Head       string `json:"head"`
	// Attempt counts the reads of this move queued again after an answer Dispatch could not read.
	Attempt int `json:"attempt,omitempty"`
}

func (ForwardMergeRead) OutboxKind() OutboxKind { return OutboxKindForwardMergeRead }
