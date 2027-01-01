//go:build testhooks

package asks

import (
	"time"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var JudgeSuggestionPageInTransactionForTest = judgeSuggestionPageInTransaction

var SuggestionOutcomePassForTest = suggestionOutcomePass

func SuggestionScheduleSettleForTest(v *suggestionSchedule) *time.Duration { return &v.settle }

var SweepSuggestionOutcomePagesForTest = sweepSuggestionOutcomePages
