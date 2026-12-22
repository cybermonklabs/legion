package record

import "github.com/sjawhar/legion/daemon/internal/dispatch"

// ForwardRead is the pending or latest answered observation of the pull request,
// stored in pull_requests.forward_read. It keeps earlier decisions for the
// same base and head so each pass can use its own comparison.
type ForwardRead struct {
	ForwardMergeRead
	Answer *dispatch.ForwardMergeAnswer `json:"answer,omitempty"`
	Clean  bool                         `json:"clean,omitempty"`
	// Previous keeps the decisions of earlier Carry reads to this read's Head.
	// A new head or base drops those decisions, not the report waiting on a read.
	Previous map[string]bool `json:"previous,omitempty"`
	Rerun    *ForwardRerun   `json:"rerun,omitempty"`
}

// ForwardRerun identifies the report waiting on a comparison. It lives on the
// stored observation, not the outbox payload, so a report can join a read already queued.
type ForwardRerun struct {
	Place int64  `json:"place"`
	Entry int64  `json:"entry"`
	Role  string `json:"role"`
	Claim string `json:"claim"`
}

// ForwardMergeRead asks the outbox for one bounded Dispatch read outside the fact transaction.
// From is the current reviewer row's approved head, never inferred from a push's previous head,
// or, for a Carry read, the head of a pass of the task. An empty From still queues the
// observation, which the executor records as not read. ID names this observation even if a later
// push returns to the same head. The remaining fields fence its generation, task, repository, PR,
// head and base branch at execution and fact application.
//
// Carry marks the read a pass of the task waits for (the workflow core's read_forward): whether
// only merges of main lead from the head of that pass to the pull request's head. It stands in any
// phase, and a failure to read it, or an answer that decides nothing, is retried on the outbox's
// backoff rather than recorded, since the core reads only a decided answer. The release before
// this field decodes outbox payloads strictly and refuses a queued row that carries it; a rollback
// first deletes those rows with store's forward_merge_carry_way_back.sql
// (docs/rollbacks/sections/rolling-back-the-release-that-asks-a-carry-read.md).
type ForwardMergeRead struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Task       string `json:"task"`
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	BaseBranch string `json:"baseBranch"`
	From       string `json:"from"`
	Head       string `json:"head"`
	Carry      bool   `json:"carry,omitempty"`
}

func (ForwardMergeRead) OutboxKind() OutboxKind { return OutboxKindForwardMergeRead }
