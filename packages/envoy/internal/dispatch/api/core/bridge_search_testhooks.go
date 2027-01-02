//go:build testhooks

package core

import (
	"time"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type NearCopyCheckFieldsForTest struct {
	Outcome string
}

func PastAnswerLeaveFuncForTest(v *PastAnswer) func(members []string) { return v.leave }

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

type ServerSearchStateFieldsForTest struct {
	CutStatementBound      time.Duration
	SearchBound            time.Duration
	SearchCutKeywordBudget time.Duration
	SearchFallbackBudget   time.Duration
}

type MeaningQueueFieldsForTest struct {
	S *Server
}

type SearchExactNumberSourceFieldsForTest struct {
	Fields []string
	Id     string
	Kind   string
}

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
