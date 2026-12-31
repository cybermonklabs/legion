//go:build testhooks

package asks

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"time"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ApplyApprovePolicyForTest = ApplyApprovePolicy

type ApproveRouteForTest = approveRoute

func NewApproveRouteForTest(f core.ApproveRouteFieldsForTest) *approveRoute {
	return &approveRoute{approvalsOnly: f.ApprovalsOnly, state: f.State, v1: f.V1}
}

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var JudgeSuggestionPageInTransactionForTest = judgeSuggestionPageInTransaction

var SuggestionOutcomePassForTest = suggestionOutcomePass

func SuggestionScheduleSettleForTest(v *suggestionSchedule) *time.Duration { return &v.settle }

var SweepSuggestionOutcomePagesForTest = sweepSuggestionOutcomePages
