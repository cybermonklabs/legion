//go:build testhooks

package statekit

import (
	"time"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CheckStatesHooksAfterComputeForTest(v *CheckStatesHooks) *func(issue string) {
	return &v.AfterCompute
}

type CheckStatesHooksForTest = CheckStatesHooks

type CheckStatesScheduleFieldsForTest struct {
	Batch    int
	MinGap   time.Duration
	Part     int
	Retry    time.Duration
	RetryMax time.Duration
	Rounds   int
}

func CheckStatesSchedulePartForTest(v *CheckStatesSchedule) *int { return &v.Part }

func CheckStatesScheduleRetryForTest(v *CheckStatesSchedule) *time.Duration { return &v.Retry }

func CheckStatesScheduleRoundsForTest(v *CheckStatesSchedule) *int { return &v.Rounds }

const DefaultStreamHeartbeatForTest = DefaultStreamHeartbeat

var GitHubSnippetFilesInitForTest = (*GitHubSnippetFiles).init

const LiveSocketPatternForTest = LiveSocketPattern

func NewCheckStatesScheduleForTest(f CheckStatesScheduleFieldsForTest) *CheckStatesSchedule {
	return &CheckStatesSchedule{Batch: f.Batch, MinGap: f.MinGap, Part: f.Part, Retry: f.Retry, RetryMax: f.RetryMax, Rounds: f.Rounds}
}

const PrioritySideDropForTest = prioritySideDrop

const PrioritySideKeepForTest = prioritySideKeep

const PrioritySideOfStatisticsForTest = prioritySideOfStatistics
