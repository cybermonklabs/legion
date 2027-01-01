package core

import (
	"time"
)

type MeaningFilteredBudget struct {
	Allowance    time.Duration `json:"-" dispatch:"private"`
	PassFraction float64       `json:"-" dispatch:"private"`
	PassRows     int64         `json:"-" dispatch:"private"`
	ExactWindows int64         `json:"-" dispatch:"private"`
}

type MeaningFilteredPath int

type MeaningFilteredOutcome int

const (
	MeaningFilteredComplete MeaningFilteredOutcome = iota + 1
	MeaningFilteredRowBound
	MeaningFilteredTimedOut
	MeaningFilteredIndexesMissing
)

func (outcome MeaningFilteredOutcome) String() string {
	switch outcome {
	case MeaningFilteredComplete:
		return SearchOutcomeOK
	case MeaningFilteredRowBound:
		return searchOutcomeRowBound
	case MeaningFilteredTimedOut:
		return SearchOutcomeTimedOut
	case MeaningFilteredIndexesMissing:
		return searchOutcomeIndexesMissing
	}
	return ""
}

type MeaningFilteredEvent struct {
	Graph       string                 `json:"-" dispatch:"private"`
	Project     string                 `json:"-" dispatch:"private"`
	Path        MeaningFilteredPath    `json:"-" dispatch:"private"`
	Started     bool                   `json:"-" dispatch:"private"`
	Allowance   time.Duration          `json:"-" dispatch:"private"`
	Preparation time.Duration          `json:"-" dispatch:"private"`
	Outcome     MeaningFilteredOutcome `json:"-" dispatch:"private"`
}

const MeaningScanTuples = 20000
