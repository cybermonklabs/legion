//go:build testhooks

package checkkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CheckStateHeadFieldsForTest struct {
	Checks       []displaymodel.CheckBlock
	CiMap        cichecks.Map
	PullRequests []checkStatePullRequest
	Repo         string
	Sha          string
}

type CheckStatePullRequestForTest = checkStatePullRequest

type CheckStateSubjectFieldsForTest struct {
	Head         string
	PullRequests []checkStatePullRequest
	Repo         string
}

func CheckStateSubjectHeadForTest(v *CheckStateSubject) string { return v.Head }

func CheckStateSubjectPullRequestsForTest(v *CheckStateSubject) []checkStatePullRequest {
	return v.PullRequests
}

func CheckStateSubjectRepoForTest(v *CheckStateSubject) string { return v.Repo }

const CiCaseNotCompletedForTest = ciCaseNotCompleted

const CiSupersededFailureForTest = ciSupersededFailure

type IssueCheckResultsForTest = IssueCheckResults

var LineWordsDropsForTest = LineWords.drops

var LineWordsForForTest = lineWordsFor

var LineWordsKeepForTest = LineWords.keep

var LoadCheckResultsForTest = LoadCheckResults

func NewCheckStateHeadForTest(f CheckStateHeadFieldsForTest) *CheckStateHead {
	return &CheckStateHead{Checks: f.Checks, CiMap: f.CiMap, PullRequests: f.PullRequests, Repo: f.Repo, Sha: f.Sha}
}

func NewCheckStatePullRequestForTest(f core.CheckStatePullRequestFieldsForTest) *checkStatePullRequest {
	return &checkStatePullRequest{IsFormer: f.IsFormer, Number: f.Number, RowRepo: f.RowRepo, WholeRead: f.WholeRead}
}

func NewCheckStateSubjectForTest(f CheckStateSubjectFieldsForTest) *CheckStateSubject {
	return &CheckStateSubject{Head: f.Head, PullRequests: f.PullRequests, Repo: f.Repo}
}

const NoCommitNamedForTest = NoCommitNamed

var ReadVerificationApprovalForTest = ReadVerificationApproval

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
