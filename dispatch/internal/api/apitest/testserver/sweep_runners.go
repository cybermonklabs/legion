//go:build testhooks

package testserver

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/asks"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

var SweepRunnerSchedule = *asks.NewSuggestionScheduleForTest(asks.SuggestionScheduleFieldsForTest{MinGap: asks.SuggestionScheduleMinGapForTest(&asks.SuggestionOutcomeScheduleForTest), Page: asks.SuggestionOutcomePageForTest})

func RecordSweepWaits(schedule *asks.SuggestionScheduleForTest, count func() int) *testwait.Stream[apitest.SweepWait] {
	waits := &testwait.Stream[apitest.SweepWait]{}
	(*asks.SuggestionScheduleWaitingForTest(schedule)) = func(at time.Time, ok bool) {
		waits.Add(apitest.SweepWait{At: at, Armed: ok, Count: count()})
	}
	return waits
}
