package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type GitHubFacts struct {
	Defaults       map[string]DefaultBranchAnswer      `json:"-" dispatch:"private"`
	HoldAnswers    map[[3]string]HoldRead              `json:"-" dispatch:"private"`
	Commits        map[[3]string]ComparedBranchCommit  `json:"-" dispatch:"private"`
	ExactCommits   map[[3]string]delivery.BranchAnswer `json:"-" dispatch:"private"`
	ExactConfirmed map[[3]string]bool                  `json:"-" dispatch:"private"`
	CiRuns         map[string]CiHeadRead               `json:"-" dispatch:"private"`
	Fills          MergeTimeFills                      `json:"-" dispatch:"private"`
	Answers        delivery.HeadAnswers                `json:"-" dispatch:"private"`
	Carried        delivery.BranchCarry                `json:"-" dispatch:"private"`
	AskedPulls     map[[2]string]bool                  `json:"-" dispatch:"private"`
	Messages       delivery.CommitMessageReads         `json:"-" dispatch:"private"`

	RepositoriesNow map[string]delivery.RepositoryNow `json:"-" dispatch:"private"`
}

// UsedAnswers are the answers that one issue's reader took, for the confirmation of its close. The
// facts it shares with other readers can hold more.
type UsedAnswers struct {
	Commits    map[[3]string]ComparedBranchCommit                 `json:"-" dispatch:"private"`
	Defaults   map[string]DefaultBranchAnswer                     `json:"-" dispatch:"private"`
	Containing map[ContainingRead][]workflowstore.ContainingMerge `json:"-" dispatch:"private"`
}

func NewUsedAnswers() UsedAnswers {
	return UsedAnswers{
		Commits:    map[[3]string]ComparedBranchCommit{},
		Defaults:   map[string]DefaultBranchAnswer{},
		Containing: map[ContainingRead][]workflowstore.ContainingMerge{},
	}
}

type RepositoryAnswer struct {
	Repo     *string `json:"-" dispatch:"private"`
	Answered bool    `json:"-" dispatch:"private"`
}

type DefaultBranchAnswer struct {
	Branch string                  `json:"-" dispatch:"private"`
	Read   delivery.RepositoryRead `json:"-" dispatch:"private"`
}

type ComparedBranchCommit struct {
	Answer delivery.BranchAnswer            `json:"-" dispatch:"private"`
	Stored delivery.StoredBranchObservation `json:"-" dispatch:"private"`
}

func RepositoryNotSeen(read delivery.RepositoryRead) bool {
	return read == delivery.RepositoryUnseen || read == delivery.RepositoryNoReader
}

func RepositoryNotSeenReason(reason string) bool {
	return reason == model.ReasonRepositoryUnreadable || reason == model.ReasonNoGitHubReader
}
