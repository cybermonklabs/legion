//go:build testhooks

package core

import (
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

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

type SearchKeywordListsForTest = SearchKeywordLists

const (
	SearchKindListsForTest          = SearchKindLists
	SearchKindListsByOwnRowsForTest = SearchKindListsByOwnRows
	SearchOneKeywordListForTest     = SearchOneKeywordList
)

type SearchKeywordListDepthsForTest struct {
	Rows, Scan, KindRows, KindScan int
	Again                          bool
}

func (d SearchKeywordListDepthsForTest) Depths() SearchKeywordListDepths {
	return SearchKeywordListDepths{Rows: d.Rows, Scan: d.Scan, KindRows: d.KindRows, KindScan: d.KindScan, Again: d.Again}
}

var SearchKeywordListCountedForTest = SearchKeywordListCounted(SearchKeywordListItemText)

var SearchKeywordListLengthStepsForTest = SearchKeywordListLengthSteps

const SearchKeywordListLengthsForTest = searchKeywordListLengths

var SearchKeywordListLengthOfForTest = searchKeywordListLengthOf

const SearchKeywordListRowsKeptForTest = SearchKeywordListRowsKept

const SearchKeywordListRowsReachedForTest = SearchKeywordListRowsReached

const SearchKeywordListReadOrderForTest = SearchKeywordListReadOrder

var SearchAsOfIssueOfForTest = SearchAsOfIssueOf

const SearchAsOfTextsOfProjectForTest = SearchAsOfTextsOfProject

type SearchBM25ReadFieldsForTest struct {
	Matched *int64
}

type SearchEngineFieldsForTest struct {
	Ranked string
}

const SearchOutcomeOKForTest = SearchOutcomeOK

const SearchOutcomeTimedOutForTest = SearchOutcomeTimedOut

type SearchStatementsFieldsForTest struct {
	Keyword       string
	MeaningEvery  string
	MeaningJoined string
	MeaningScoped string
}

const SearchStepWordsReadForTest = SearchStepWordsRead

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

const ServiceLoginPrefixForTest = ServiceLoginPrefix

var (
	RelatedTermReadOptionsForTest = relatedTermReadOptions
)

func FillRecordReadLastForTest(v *fillRecordRead) *atomic.Int32 { return &v.last }

func FillRecordReadRereadAtForTest(v *fillRecordRead) *atomic.Int64 { return &v.rereadAt }

var FillRecordReadStateForTest = (*fillRecordRead).State

func MeaningFilteredBudgetAllowanceForTest(v *MeaningFilteredBudget) *time.Duration {
	return &v.Allowance
}

func MeaningFilteredBudgetExactWindowsForTest(v *MeaningFilteredBudget) *int64 {
	return &v.ExactWindows
}

func MeaningFilteredBudgetPassFractionForTest(v *MeaningFilteredBudget) *float64 {
	return &v.PassFraction
}

func MeaningFilteredBudgetPassRowsForTest(v *MeaningFilteredBudget) *int64 { return &v.PassRows }

func MeaningFilteredEventGraphForTest(v *MeaningFilteredEvent) string { return v.Graph }

func MeaningFilteredEventOutcomeForTest(v *MeaningFilteredEvent) MeaningFilteredOutcome {
	return v.Outcome
}

func MeaningFilteredEventPathForTest(v *MeaningFilteredEvent) MeaningFilteredPath { return v.Path }

func MeaningFilteredEventPreparationForTest(v *MeaningFilteredEvent) time.Duration {
	return v.Preparation
}

func MeaningFilteredEventProjectForTest(v *MeaningFilteredEvent) string { return v.Project }

func MeaningFilteredEventStartedForTest(v *MeaningFilteredEvent) bool { return v.Started }

func MeaningItemSeenColdForTest(v *MeaningItemSeen) bool { return v.Cold }

func MeaningItemSeenConnForTest(v *MeaningItemSeen) int { return v.Conn }

func MeaningItemSeenFilteredForTest(v *MeaningItemSeen) MeaningFilteredPath { return v.Filtered }

func MeaningItemSeenGraphForTest(v *MeaningItemSeen) string { return v.Graph }

func MeaningItemSeenKindForTest(v *MeaningItemSeen) MeaningItemKind { return v.Kind }

func MeaningItemSeenProjectsForTest(v *MeaningItemSeen) []string { return v.Projects }

func MeaningItemSeenRoleForTest(v *MeaningItemSeen) MeaningRole { return v.Role }

func MeaningItemSeenShareForTest(v *MeaningItemSeen) time.Duration { return v.Share }

type MeaningConnStateFieldsForTest struct {
	Role MeaningRole
}

type MeaningFilteredBudgetFieldsForTest struct {
	Allowance    time.Duration
	PassFraction float64
	PassRows     int64
	ExactWindows int64
}

func NewMeaningFilteredBudgetForTest(f MeaningFilteredBudgetFieldsForTest) *MeaningFilteredBudget {
	return &MeaningFilteredBudget{Allowance: f.Allowance, PassFraction: f.PassFraction, PassRows: f.PassRows, ExactWindows: f.ExactWindows}
}

type MeaningQueueFieldsForTest struct {
	S *Server
}

type MeaningSettingFieldsForTest struct {
	Name    string
	Value   string
	Restore string
}

func NewMeaningSettingForTest(f MeaningSettingFieldsForTest) *MeaningSetting {
	return &MeaningSetting{Name: f.Name, Value: f.Value, Restore: f.Restore}
}

type RelatedMeaningSlotFieldsForTest struct {
	Slots MeaningSlots
}

const FillDoneForTest = FillDone

const FillNotDoneForTest = FillNotDone

type FillRecordReadForTest = fillRecordRead

const FillRecordRereadForTest = fillRecordReread

type FillStateForTest = FillState

const FillUnreadForTest = FillUnread

type MeaningFilteredBudgetForTest = MeaningFilteredBudget

const MeaningFilteredCompleteForTest = MeaningFilteredComplete

type MeaningFilteredEventForTest = MeaningFilteredEvent

const MeaningFilteredIndexesMissingForTest = MeaningFilteredIndexesMissing

type MeaningFilteredOutcomeForTest = MeaningFilteredOutcome

type MeaningFilteredPathForTest = MeaningFilteredPath

const MeaningFilteredRowBoundForTest = MeaningFilteredRowBound

const MeaningFilteredTimedOutForTest = MeaningFilteredTimedOut

type MeaningItemKindForTest = MeaningItemKind

type MeaningItemSeenForTest = MeaningItemSeen

type MeaningRoleForTest = MeaningRole

type MeaningSettingForTest = MeaningSetting

var MeaningWalkBreakEvenVectorsForTest = MeaningWalkBreakEvenVectors

type SearchExactNumberSourceFieldsForTest struct {
	Fields []string
	Id     string
	Kind   string
}

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
