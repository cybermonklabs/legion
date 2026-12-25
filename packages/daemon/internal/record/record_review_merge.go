package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
	Author         string           `json:"author,omitempty"`
	PullRequest    *StepPullRequest `json:"pullRequest,omitempty"`
}

func (d *ReviewDecision) CarryReviewSource(prior *ReviewDecision) {
	if d != nil && prior != nil && d.State == prior.State && d.Head == prior.Head &&
		d.Body == prior.Body && d.Person == prior.Person &&
		(d.ReviewID == 0 || d.ReviewID == prior.ReviewID) && (d.Author == "" || d.Author == prior.Author) {
		d.ReviewID, d.Author, d.PullRequest = prior.ReviewID, prior.Author, prior.PullRequest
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
