//go:build testhooks

package graphkit

import (
	apicontext "context"
	apitime "time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apimodel "github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var DuplicateEqualLexemesQueryForTest = duplicateEqualLexemesQuery

func NearCopyCheckRowIdForTest(v *NearCopyCheckRow) string { return v.id }

func NearCopyCheckRowIssueForTest(v *NearCopyCheckRow) *string { return &v.Issue }

type NearCopyCheckCandidateForTest = nearCopyCheckCandidate

const NearCopyCheckFailedForTest = nearCopyCheckFailed

func NewNearCopyCheckForTest(f core.NearCopyCheckFieldsForTest) *NearCopyCheck {
	return &NearCopyCheck{Outcome: f.Outcome}
}

var (
	DuplicateGateResultNudgeForTest    = duplicateGateResult.Nudge
	DuplicateGateResultRefusalsForTest = duplicateGateResult.Refusals
	DuplicateGateTextForTest           = duplicateGateText
	DuplicateKeyLexemesForTest         = duplicateKeyLexemes
	DuplicateScoreQueryForTest         = duplicateScoreQuery

	NearCopyDecimalForTest = nearCopyDecimal

	ServerDuplicateGateForTest = func(s *core.Server, ctx apicontext.Context, who apimodel.Actor, project string, title string, spec string, ancestors []string) duplicateGateResult {
		return Of(s).DuplicateGate(ctx, who, project, title, spec, ancestors)
	}

	ServerReadDuplicateCandidatesForTest = func(s *core.Server, ctx apicontext.Context, who apimodel.Actor, project string, title string, spec string, ancestors []string, bound apitime.Duration, floor float64) ([]scoredDuplicate, error) {
		return Of(s).readDuplicateCandidates(ctx, who, project, title, spec, ancestors, bound, floor)
	}
)

var DuplicateLatestDocumentVectorSQLForTest = duplicateLatestDocumentVectorSQL

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
