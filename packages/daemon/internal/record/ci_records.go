package record

import (
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

type AttemptRun struct {
	Name             string        `json:"name"`
	ID               int64         `json:"id"`
	Head             string        `json:"head,omitempty"`
	Conclusion       RunConclusion `json:"conclusion,omitempty"`
	GitHubConclusion string        `json:"githubConclusion,omitempty"`
	AppID            int64         `json:"appId,omitempty"`
	Verdict          RunVerdict    `json:"verdict,omitzero"`
}

func (run AttemptRun) RanNothing() bool {
	return cievidence.Conclusion(run.GitHubConclusion).RanNothing() && run.Conclusion != RunFailed && run.Conclusion != RunCancelled
}

type RunVerdict struct {
	ID               int64         `json:"id"`
	Conclusion       RunConclusion `json:"conclusion"`
	GitHubConclusion string        `json:"githubConclusion,omitempty"`
}

type RunConclusion string

const (
	RunSucceeded RunConclusion = "succeeded"
	RunSkipped   RunConclusion = "skipped"
	RunFailed    RunConclusion = "failed"
	RunCancelled RunConclusion = "cancelled"
)

type CommitStatus struct {
	Context   string            `json:"context"`
	State     CommitStatusState `json:"state"`
	CreatedAt time.Time         `json:"created_at"`
	Head      string            `json:"head,omitempty"`
}

type CommitStatusState string

const (
	CommitStatusSuccess CommitStatusState = "success"
	CommitStatusFailure CommitStatusState = "failure"
	CommitStatusError   CommitStatusState = "error"
)

func (s CommitStatus) Failed() bool {
	return s.State == CommitStatusFailure || s.State == CommitStatusError
}

func (s CommitStatus) StampedWith(head string) bool {
	return s.Head != "" && s.Head == head
}

type ClassifiedPush struct {
	SHA         string `json:"sha"`
	Before      string `json:"before,omitempty"`
	ByReviewApp bool   `json:"byReviewApp,omitempty"`
	Sender      string `json:"sender,omitempty"`
}

type HeadRun struct {
	Anchor  Judgement        `json:"anchor"`
	Pushes  []ClassifiedPush `json:"pushes"`
	Names   []Named          `json:"names,omitempty"`
	Since   time.Time        `json:"since,omitzero"`
	Settled []Settlement     `json:"-"`
	Steps   []RunStep        `json:"steps"`
}

type Named struct {
	Before string    `json:"before"`
	SHA    string    `json:"sha"`
	Sender string    `json:"sender"`
	At     time.Time `json:"at,omitzero"`
}

type Judgement struct {
	HeadSHA            string          `json:"headSha"`
	CheckedHead        string          `json:"checkedHead,omitempty"`
	Failing            []string        `json:"failing"`
	Cancelled          []string        `json:"cancelled"`
	CheckRuns          []AttemptRun    `json:"checkRuns"`
	Generation         int64           `json:"generation,omitempty"`
	Snapshot           string          `json:"snapshot,omitempty"`
	Report             *CheckRunReport `json:"report,omitempty"`
	Statuses           []CommitStatus  `json:"statuses,omitempty"`
	Moves              []Move          `json:"moves,omitempty"`
	Mergeability       Mergeability    `json:"mergeability,omitempty"`
	MergeState         MergeState      `json:"mergeState,omitempty"`
	ReviewsRequested   *int            `json:"reviewsRequested,omitempty"`
	HeadChecks         HeadChecks      `json:"headChecks,omitempty"`
	NullMergeableReads int             `json:"nullMergeableReads,omitempty"`
	NullMergeableSince time.Time       `json:"nullMergeableSince,omitzero"`
	EvidenceReadAt     time.Time       `json:"evidenceReadAt,omitzero"`
	StateReadAt        time.Time       `json:"stateReadAt,omitzero"`
}

type Move struct {
	Before  string           `json:"before"`
	SHA     string           `json:"sha"`
	Pushed  bool             `json:"pushed,omitempty"`
	Repeats []ClassifiedPush `json:"repeats,omitempty"`
}

type RunStep struct {
	Head       string      `json:"head,omitempty"`
	Before     string      `json:"before,omitempty"`
	Sender     string      `json:"sender,omitempty"`
	SyncedAt   time.Time   `json:"syncedAt,omitzero"`
	Settlement *Settlement `json:"settlement,omitempty"`
	Reopened   bool        `json:"reopened,omitempty"`
}

type Settlement struct {
	Head       string          `json:"head"`
	CheckRuns  []AttemptRun    `json:"checkRuns"`
	Generation int64           `json:"generation"`
	Snapshot   string          `json:"snapshot"`
	Report     *CheckRunReport `json:"report,omitempty"`
	Failing    []string        `json:"failing"`
	Cancelled  []string        `json:"cancelled"`
	Concluded  []AttemptRun    `json:"concluded,omitempty"`
	Statuses   []CommitStatus  `json:"statuses,omitempty"`
}
