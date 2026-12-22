package record

import (
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// ForwardRead is the newest forward-merge observation of a pull request and its one Dispatch
// answer (PullRequest.ForwardRead), stored as pull_requests.forward_read, null for nil
// (migration 20261208190641). Answer is nil while pending. Neither pending nor answered
// reads change the independent merge-forward ask.
type ForwardRead struct {
	ForwardMergeRead
	Answer *dispatch.ForwardMergeAnswer `json:"answer,omitempty"`
	Clean  bool                         `json:"clean,omitempty"`
	// History holds earlier decided answers, by source head, in this read's head and base scope.
	History map[string]bool `json:"history,omitempty"`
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

// MatchesPullRequest reports whether the read belongs to this generation, task, and pull request
// at its current head and base branch.
func (r ForwardMergeRead) MatchesPullRequest(pr PullRequest, generation uint64) bool {
	return r.Generation == generation && r.Task == pr.Task && strings.EqualFold(r.Repo, pr.Repo) &&
		r.Number == pr.Number && r.Head == pr.HeadSHA && r.BaseBranch == pr.Base
}

func (ForwardMergeRead) OutboxKind() OutboxKind { return OutboxKindForwardMergeRead }
