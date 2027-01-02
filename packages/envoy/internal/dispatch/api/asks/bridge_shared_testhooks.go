//go:build testhooks

package asks

import (
	"time"

	"github.com/sjawhar/envoy/clock"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AskRewriteRunForTest = AskRewriteRun

func NewSuggestionScheduleForTest(f SuggestionScheduleFieldsForTest) *suggestionSchedule {
	return &suggestionSchedule{minGap: f.MinGap, page: f.Page}
}

var RunSuggestionOutcomeSweepForTest = runSuggestionOutcomeSweep

const SuggestionOutcomePageForTest = suggestionOutcomePage

var SuggestionOutcomePassForTest = suggestionOutcomePass

var SuggestionOutcomeScheduleForTest = suggestionOutcomeSchedule

func SuggestionScheduleClockForTest(v *suggestionSchedule) *clock.Clock { return &v.clock }

type SuggestionScheduleFieldsForTest struct {
	MinGap time.Duration
	Page   int
}

type SuggestionScheduleForTest = suggestionSchedule

func SuggestionScheduleMinGapForTest(v *suggestionSchedule) time.Duration { return v.minGap }

func SuggestionScheduleWaitingForTest(v *suggestionSchedule) *func(at time.Time, ok bool) {
	return &v.hooks.Waiting
}
