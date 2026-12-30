package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

type ReviewDecision struct {
	State          string               `json:"state"`
	Body           string               `json:"body,omitempty"`
	Head           string               `json:"head,omitempty"`
	Refused        string               `json:"refused,omitempty"`
	ToldStuckHead  string               `json:"toldStuckHead,omitempty"`
	ToldStuckState MergeState           `json:"toldStuckState,omitempty"`
	ToldStuck      []StuckTold          `json:"toldStuck,omitempty"`
	Person         bool                 `json:"person,omitempty"`
	DeferredStuck  *DeferredReviewStuck `json:"deferredStuck,omitempty"`
	ReviewID       int64                `json:"reviewId,omitempty"`
	PullRequest    *StepPullRequest     `json:"pullRequest,omitempty"`
	// SubmittedOn names the pull request the review was submitted on. A review of another pull request
	// at the same head also decides the task's round, but only the review app's approval submitted on
	// the task's own pull request carries to a later head of it (classify.ApprovalOn).
	SubmittedOn *StepPullRequest `json:"submittedOn,omitempty"`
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

type DeferredReviewStuck struct {
	Repo           string `json:"repo"`
	Number         int    `json:"number"`
	Head           string `json:"head"`
	HandoffRecord  string `json:"handoffRecord"`
	HandoffVersion int    `json:"handoffVersion"`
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

type MergeForward struct {
	Head       string               `json:"head"`
	Base       string               `json:"base"`
	Role       claim.Role           `json:"role,omitempty"`
	Phase      phase.Phase          `json:"phase"`
	Own        bool                 `json:"own,omitempty"`
	Why        ConflictWhy          `json:"why"`
	Checks     []string             `json:"checks,omitempty"`
	AskedAt    time.Time            `json:"askedAt"`
	Landed     string               `json:"landed,omitempty"`
	Earlier    []LandedMergeForward `json:"earlier,omitempty"`
	Withdrawn  bool                 `json:"withdrawn,omitempty"`
	SentLaunch uint64               `json:"sentLaunch,omitempty"`
}

func (m MergeForward) Asked() claim.Role {
	if m.Role == "" {
		return claim.RoleImplementer
	}
	return m.Role
}

type LandedMergeForward struct {
	Head   string `json:"head"`
	Landed string `json:"landed"`
}

type ConflictNoticeState struct {
	Head       string      `json:"head"`
	Generation uint64      `json:"generation"`
	Phase      phase.Phase `json:"phase"`
	Owner      claim.Token `json:"owner"`
	Delivered  bool        `json:"delivered,omitempty"`
	SentLaunch uint64      `json:"sentLaunch,omitempty"`
}

type ConflictWhy string

const (
	ConflictMergeNext       ConflictWhy = "merge-next"
	ConflictRulesUnread     ConflictWhy = "base-rules-unread"
	ConflictRequiresCurrent ConflictWhy = "base-requires-current"
	ConflictCheckNotGreen   ConflictWhy = "required-check-not-green"
)

type BaseRules struct {
	Required []string
	Strict   bool
	Unread   string
}
