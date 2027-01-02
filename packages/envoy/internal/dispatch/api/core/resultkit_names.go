package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/resultkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These names go when their last user names them in core/resultkit.
type (
	CheckResultSupersessionInput = resultkit.CheckResultSupersessionInput
	CiApp                        = resultkit.CiApp
	CiHeadRead                   = resultkit.CiHeadRead
	CiRun                        = resultkit.CiRun
	CloseBasisEdit               = resultkit.CloseBasisEdit
	CloseCheckBasis              = resultkit.CloseCheckBasis
	CloseCheckComparisons        = resultkit.CloseCheckComparisons
	CloseCheckHead               = resultkit.CloseCheckHead
	CloseCheckInputs             = resultkit.CloseCheckInputs
	CloseCheckRead               = resultkit.CloseCheckRead
	CloseDeployReads             = resultkit.CloseDeployReads
	ComparedBranchCommit         = resultkit.ComparedBranchCommit
	ContainingRead               = resultkit.ContainingRead
	DefaultBranchAnswer          = resultkit.DefaultBranchAnswer
	DeployRecorderOwner          = resultkit.DeployRecorderOwner
	DeployRecorderRow            = resultkit.DeployRecorderRow
	DeployRecorderRows           = resultkit.DeployRecorderRows
	GitHubFacts                  = resultkit.GitHubFacts
	HoldRead                     = resultkit.HoldRead
	MergeRow                     = resultkit.MergeRow
	MergeTimeFills               = resultkit.MergeTimeFills
	RecordedBase                 = resultkit.RecordedBase
	RecordedBranchHead           = resultkit.RecordedBranchHead
	RefreshedMerge               = resultkit.RefreshedMerge
	RefreshedRead                = resultkit.RefreshedRead
	RepositoryAnswer             = resultkit.RepositoryAnswer
	UsedAnswers                  = resultkit.UsedAnswers
)

const (
	AfterMergeCurrencyText           = resultkit.AfterMergeCurrencyText
	CheckResultColumnsAfterObserved  = resultkit.CheckResultColumnsAfterObserved
	CheckResultColumnsBeforeObserved = resultkit.CheckResultColumnsBeforeObserved
	CheckResultSelectWithoutObserved = resultkit.CheckResultSelectWithoutObserved
	CiResultIDPrefix                 = resultkit.CiResultIDPrefix
	CiResultRole                     = resultkit.CiResultRole
)

var (
	CheckResultRequest  = resultkit.CheckResultRequest
	ErrStaleCloseChecks = resultkit.ErrStaleCloseChecks
)

func AtRecordedBase(repo string, branch string, merge string) model.ResultCommitStands {
	return resultkit.AtRecordedBase(repo, branch, merge)
}

func EvidenceAmong(every model.PassStandsSubject, seen model.PassStandsSubject, withheld map[string]bool) model.PassStandsSubject {
	return resultkit.EvidenceAmong(every, seen, withheld)
}

func NewUsedAnswers() resultkit.UsedAnswers {
	return resultkit.NewUsedAnswers()
}

func ProjectKeptResult(ctx context.Context, q wirekit.Queryer, body []byte) ([]byte, error) {
	return resultkit.ProjectKeptResult(ctx, q, body)
}

func RepositoryNotSeen(read delivery.RepositoryRead) bool {
	return resultkit.RepositoryNotSeen(read)
}

func RepositoryNotSeenReason(reason string) bool {
	return resultkit.RepositoryNotSeenReason(reason)
}

func SeenResults(ctx context.Context, results []displaymodel.CheckResult) []displaymodel.CheckResult {
	return resultkit.SeenResults(ctx, results)
}

func SeesResult(ctx context.Context, q wirekit.Queryer, id string) (bool, error) {
	return resultkit.SeesResult(ctx, q, id)
}

func SessionOf(actor model.Actor) string {
	return resultkit.SessionOf(actor)
}

func WholeSubject(stands displaymodel.CheckPassStands) model.PassStandsSubject {
	return resultkit.WholeSubject(stands)
}

func WithheldResults(ctx context.Context, results []displaymodel.CheckResult) map[string]bool {
	return resultkit.WithheldResults(ctx, results)
}

func WithholdUnseenSupersession(ctx context.Context, q wirekit.Queryer, result *displaymodel.CheckResult) error {
	return resultkit.WithholdUnseenSupersession(ctx, q, result)
}
