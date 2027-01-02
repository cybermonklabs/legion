package record

import (
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

type ReviewDecision struct {
	State          string           `json:"state"`
	Body           string           `json:"body,omitempty"`
	Head           string           `json:"head,omitempty"`
	Refused        string           `json:"refused,omitempty"`
	ToldStuckHead  string           `json:"toldStuckHead,omitempty"`
	ToldStuckState MergeState       `json:"toldStuckState,omitempty"`
	ToldStuck      []StuckTold      `json:"toldStuck,omitempty"`
	Person         bool             `json:"person,omitempty"`
	ReviewID       int64            `json:"reviewId,omitempty"`
	PullRequest    *StepPullRequest `json:"pullRequest,omitempty"`
}

func (d *ReviewDecision) CarryReviewSource(prior *ReviewDecision) {
	if d != nil && prior != nil && d.State == prior.State && d.Head == prior.Head &&
		d.Body == prior.Body && d.Person == prior.Person {
		d.ReviewID, d.PullRequest = prior.ReviewID, prior.PullRequest
	}
}

func (d *ReviewDecision) PullRequestAt(head string) *StepPullRequest {
	if d == nil || head == "" || d.Head != head {
		return nil
	}
	return d.PullRequest
}

type StuckTold struct {
	State MergeState `json:"state,omitempty"`
	Hold  StuckHold  `json:"hold,omitempty"`
}

type StuckHold string

const (
	StuckHoldMergeableNull   StuckHold = "mergeable-null"
	StuckHoldReviewRequested StuckHold = "review-requested"
)

type ReviewOrder struct {
	SubmittedAt time.Time
	ID          int64
}

func (o ReviewOrder) After(other ReviewOrder) bool {
	if !o.SubmittedAt.IsZero() && !other.SubmittedAt.IsZero() && !o.SubmittedAt.Equal(other.SubmittedAt) {
		return o.SubmittedAt.After(other.SubmittedAt)
	}
	return o.ID > other.ID
}

type DirectReview struct {
	Order    ReviewOrder     `json:"order"`
	Head     string          `json:"head"`
	Decision *ReviewDecision `json:"decision,omitempty"`
}

type ConflictRead struct {
	Head string    `json:"head"`
	Base string    `json:"base"`
	At   time.Time `json:"at"`
}

type ConflictNoticeState struct {
	Head       string      `json:"head"`
	Generation uint64      `json:"generation"`
	Phase      phase.Phase `json:"phase"`
	Owner      claim.Token `json:"owner"`
	Delivered  bool        `json:"delivered,omitempty"`
	SentLaunch uint64      `json:"sentLaunch,omitempty"`
}

// Sent says that a notice of this conflict went out, whether or not a session has read it.
func (s ConflictNoticeState) Sent() bool { return s.Delivered || s.SentLaunch != 0 }

type ReviewEvent string

const (
	ReviewApprove        ReviewEvent = "approve"
	ReviewRequestChanges ReviewEvent = "request_changes"
	ReviewComment        ReviewEvent = "comment"
)
