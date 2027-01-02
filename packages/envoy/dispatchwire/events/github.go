// Package events holds the types and the payloads of Dispatch's events, a file for each subject.
package events

import (
	"time"

	"github.com/sjawhar/envoy/commitid"
)

// GitHubRepositoryInvalidatedEvent is the type of the event that Dispatch's delivery intake
// appends when a verified GitHub event ends the authority of one or more repositories
// (delivery's applyGitHubAuthority). Its payload is GitHubRepositoryInvalidatedEventPayload.
const GitHubRepositoryInvalidatedEvent = "github_repository.invalidated"

// GitHubRepositoryInvalidatedEventPayload is `github_repository.invalidated`: a verified GitHub
// event moved the invalidation generation of the repositories it names. RepositoryIDs are their
// numeric GitHub ids as decimal strings, the ids that the snippet route sends in
// X-Dispatch-Snippet-Repository-ID. EveryRepository is true where the event named every
// repository, and then RepositoryIDs is empty; a limited member gets each of these events in that
// form, since a repository can be another project's. A browser deletes each snippet answer it keeps of a
// named repository, and each kept answer without lines, which names no repository; it withdraws
// those repositories' drawn snippets, discards a read of them still in flight and asks for none of
// them again on a body already open. The event grants nothing, and it changes no document. A
// repository belongs to no project, so the event names no owner: the outbox publishes it
// nowhere, and it never notifies (events.Quiet).
type GitHubRepositoryInvalidatedEventPayload struct {
	RepositoryIDs   []string `json:"repository_ids"`
	EveryRepository bool     `json:"every_repository"`
}

// GitHubReviewSubmittedEvent names a review submitted on a pull request attributed to an issue.
const GitHubReviewSubmittedEvent = "issue.github_review_submitted"

// GitHubReviewIntakeActor identifies the system writer of submitted review events.
const GitHubReviewIntakeActor = "delivery-github-review"

// GitHubReviewSubmitted holds the submitted review and the pull request's observed heads. Body is
// the review's text as the listener's envelope of the review carries it: where BodyTruncated, only
// its first part, and the rest is on GitHub.
type GitHubReviewSubmitted struct {
	Repo           string     `json:"repo"`
	Number         int        `json:"number"`
	RepositoryID   int64      `json:"repository_id"`
	PullID         int64      `json:"pull_id"`
	Branch         string     `json:"branch"`
	ReviewID       int64      `json:"review_id"`
	ReviewNodeID   string     `json:"review_node_id,omitempty"`
	Author         string     `json:"author"`
	AuthorID       int64      `json:"author_id,omitempty"`
	AuthorNodeID   string     `json:"author_node_id,omitempty"`
	AuthorType     string     `json:"author_type,omitempty"`
	State          string     `json:"state"`
	Body           string     `json:"body,omitempty"`
	BodyTruncated  bool       `json:"body_truncated,omitempty"`
	ScopedRead     bool       `json:"scoped_read,omitempty"`
	ReviewedCommit string     `json:"reviewed_commit"`
	WebhookHead    string     `json:"webhook_head"`
	WebhookHeadAt  *time.Time `json:"webhook_head_at,omitempty"`
	CurrentHead    string     `json:"current_head"`
	SubmittedAt    time.Time  `json:"submitted_at"`
	DeliveryID     string     `json:"delivery_id"`
}

// Valid reports whether a submitted review has a complete GitHub and branch identity.
func (r GitHubReviewSubmitted) Valid() bool {
	return r.Branch != "" && r.ValidSubmission() &&
		(r.CurrentHead == "" || commitid.Valid(r.CurrentHead) && !commitid.Zero(r.CurrentHead))
}

// ValidSubmission reports whether the signed review identifies its exact pull and reviewed commit.
func (r GitHubReviewSubmitted) ValidSubmission() bool {
	return r.Repo != "" && r.Number > 0 && r.RepositoryID > 0 && r.PullID > 0 &&
		r.ReviewID > 0 && r.Author != "" && r.DeliveryID != "" && !r.SubmittedAt.IsZero() &&
		ReviewSubmissionState(r.State) && commitid.Valid(r.ReviewedCommit) && !commitid.Zero(r.ReviewedCommit) &&
		commitid.Valid(r.WebhookHead) && !commitid.Zero(r.WebhookHead)
}

// ReviewSubmissionState reports whether a state describes a submitted GitHub review.
func ReviewSubmissionState(state string) bool {
	switch state {
	case "APPROVED", "CHANGES_REQUESTED", "COMMENTED":
		return true
	default:
		return false
	}
}
