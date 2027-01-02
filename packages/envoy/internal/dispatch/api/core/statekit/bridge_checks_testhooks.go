//go:build testhooks

package statekit

import (
	"time"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CheckStatesHooksAfterMarksForTest(v *CheckStatesHooks) *func(issue string) { return &v.AfterMarks }

func CheckStatesHooksAfterPartForTest(v *CheckStatesHooks) *func(issue string) { return &v.AfterPart }

type CheckStatesHooksFieldsForTest struct {
	AfterCompute func(issue string)
	AfterMarks   func(issue string)
}

func CheckStatesHooksWaitingForTest(v *CheckStatesHooks) *func(at time.Time, ok bool) {
	return &v.Woken.Waiting
}

func CheckStatesScheduleMinGapForTest(v *CheckStatesSchedule) time.Duration { return v.MinGap }

func NewCheckStatesHooksForTest(f CheckStatesHooksFieldsForTest) *CheckStatesHooks {
	return &CheckStatesHooks{AfterCompute: f.AfterCompute, AfterMarks: f.AfterMarks}
}

const ResultsComputationConcurrencyForTest = resultsComputationConcurrency
