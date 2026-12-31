//go:build testhooks

package testserver

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var SweepRunnerSchedule = *api.NewSuggestionScheduleForTest(api.SuggestionScheduleFieldsForTest{MinGap: api.SuggestionScheduleMinGapForTest(&api.SuggestionOutcomeScheduleForTest), Page: api.SuggestionOutcomePageForTest})

func RecordSweepWaits(schedule *api.SuggestionScheduleForTest, pages func() int) *testwait.Stream[apitest.SweepWait] {
	waits := &testwait.Stream[apitest.SweepWait]{}
	(*api.SuggestionScheduleWaitingForTest(schedule)) = func(at time.Time, ok bool) {
		waits.Add(apitest.SweepWait{At: at, Armed: ok, Pages: pages()})
	}
	return waits
}
