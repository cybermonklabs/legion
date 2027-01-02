//go:build testhooks

package core

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

type CiHeadKeyFieldsForTest struct {
	Commit string
	Repo   string
}

type CiRecordReadFieldsForTest struct {
	Held   bool
	Number int
	State  cistore.State
}

type GateOpenHeadsFieldsForTest struct {
	Number int
	Repo   string
}

type HeadSubjectFieldsForTest struct {
	Basis model.CheckBasis
	Repo  string
}

func NewCheckStatesHooksForTest(f CheckStatesHooksFieldsForTest) *CheckStatesHooks {
	return &CheckStatesHooks{AfterCompute: f.AfterCompute, AfterMarks: f.AfterMarks}
}

const ResultsComputationConcurrencyForTest = resultsComputationConcurrency

func (s *Server) ResultsReadSlotsUsedForTest() int { return len(s.ResultsReads.slots) }

func (s *Server) SetResultsReadWaitForTest(wait func(context.Context)) {
	s.ResultsReads.hooks.waiting.Store(&wait)
}
