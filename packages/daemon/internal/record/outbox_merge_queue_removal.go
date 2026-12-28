package record

import "fmt"

// MergeQueueRemoval is an outbox row that tells an issue's current merger that its pull request
// left GitHub's merge queue. Dispatch's pull_request.dequeued event, its id Event, queues it
// (once per event: processed_events and the outbox_merge_queue_removal_once index); the daemon
// reads no GitHub for it. Repo, Number and Head are the event's pull request and the head GitHub's
// removal names, and Reason is GitHub's reason for the removal, which may be empty.
type MergeQueueRemoval struct {
	Event  int64  `json:"event"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Head   string `json:"head"`
	Reason string `json:"reason,omitempty"`
}

func (MergeQueueRemoval) OutboxKind() OutboxKind { return OutboxKindMergeQueueRemoval }

// RepoOf answers the repository the removal names, or issueRepo where it names none.
func (p MergeQueueRemoval) RepoOf(issueRepo string) string {
	if p.Repo == "" {
		return issueRepo
	}
	return p.Repo
}

// Message is the text the merger receives: the issue, the pull request and the head that left
// the queue, as the daemon wrote it before the removal came through Dispatch.
func (p MergeQueueRemoval) Message(issue, repo string) string {
	return fmt.Sprintf("%s: pull request %s#%d left the merge queue at head %s."+
		" This message does not give the reason for the removal."+
		" Read the pull request and its removals on GitHub."+
		" Then act on what you read.",
		issue, repo, p.Number, p.Head)
}
