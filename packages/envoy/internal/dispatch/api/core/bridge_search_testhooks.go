//go:build testhooks

package core

import (
	"time"

	"golang.org/x/sync/semaphore"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const MeaningSearchLimitForTest = MeaningSearchLimit

func MeaningSlotsRelatedWorkForTest(v *MeaningSlots) *semaphore.Weighted { return v.RelatedWork }

func MeaningSlotsRelatedWorkOfForTest(v MeaningSlots) *semaphore.Weighted { return v.RelatedWork }

func MeaningSlotsSharedForTest(v *MeaningSlots) *semaphore.Weighted { return v.Shared }

func MeaningSlotsSharedOfForTest(v MeaningSlots) *semaphore.Weighted { return v.Shared }

type NearCopyCheckFieldsForTest struct {
	Outcome string
}

func PastAnswerLeaveFuncForTest(v *PastAnswer) func(members []string) { return v.leave }

var ProjectKeyProblemForTest = ProjectKeyProblem

type RelatedExclusionFieldsForTest struct {
	ArtifactID string
	IssueKey   string
}

type SearchBM25ReadFieldsForTest struct {
	Matched *int64
}

type SearchEngineFieldsForTest struct {
	Ranked string
}

type SearchStatementsFieldsForTest struct {
	Keyword       string
	MeaningEvery  string
	MeaningJoined string
	MeaningScoped string
}

type SearchStepClockFieldsForTest struct {
	Name    string
	Started time.Time
}

type SearchTraceFieldsForTest struct {
	Id string
}

type ServerSearchStateFieldsForTest struct {
	CutStatementBound      time.Duration
	SearchBound            time.Duration
	SearchCutKeywordBudget time.Duration
	SearchFallbackBudget   time.Duration
}

const ServiceLoginPrefixForTest = ServiceLoginPrefix

type SearchExactNumberSourceFieldsForTest struct {
	Fields []string
	Id     string
	Kind   string
}

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
