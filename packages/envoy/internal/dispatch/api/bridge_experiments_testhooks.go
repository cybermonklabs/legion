//go:build testhooks

package api

import (
	"context"
	"math/big"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// What the tests of experiments alone borrow of this package's private parts. Each goes when the
// code it names has a package of its own.

type ExperimentActivityReadForTest = experimentActivityRead

type ExperimentCacheReadForTest = experimentCacheRead

type ExperimentChangedPathReadForTest = experimentChangedPathRead

const ExperimentCoverageCompleteForTest = experimentCoverageComplete

var ExperimentCoveringHoursForTest = experimentCoveringHours

var ExperimentCoveringPiecesForTest = experimentCoveringPieces

const ExperimentDeclarationsCompleteForTest = experimentDeclarationsComplete

type ExperimentDeliveredReadForTest = experimentDeliveredRead

const ExperimentDirectPushForTest = experimentDirectPush

type ExperimentDurationForTest = experimentDuration

const ExperimentGapAttributionForTest = experimentGapAttribution

var ExperimentGapWordsForTest = experimentGapWords

func ExperimentGradeAnswerFactsForTest(v *experimentGradeAnswer) *[]telemetry.ExperimentGradeFact {
	return &v.facts
}

type ExperimentGradeAnswerFieldsForTest struct {
	Facts []telemetry.ExperimentGradeFact
	Since time.Time
	Until time.Time
}

type ExperimentGradeAnswerForTest = experimentGradeAnswer

const ExperimentGradeEvidenceOKForTest = experimentGradeEvidenceOK

type ExperimentGradeMeasureReadForTest = experimentGradeMeasureRead

func ExperimentGradeReadAnswersForTest(v *experimentGradeRead) *[]experimentGradeAnswer {
	return &v.answers
}

var ExperimentGradeReadFactsForTest = experimentGradeRead.facts

type ExperimentGradeReadFieldsForTest struct {
	Answers []experimentGradeAnswer
	Reason  string
}

type ExperimentGradeReadForTest = experimentGradeRead

var ExperimentGradeRunOfForTest = experimentGradeRunOf

const ExperimentGradedForTest = experimentGraded

const ExperimentGradesBeforeDaysForTest = experimentGradesBeforeDays

var ExperimentGradesListedAtForTest = experimentGradesListedAt

var ExperimentGradesOfForTest = experimentGradesOf

type ExperimentGradesReadForTest = experimentGradesRead

type ExperimentGroupForTest = experimentGroup

func ExperimentGroupSessionsForTest(v *experimentGroup) *int { return &v.sessions }

func ExperimentGroupSplitForTest(v *experimentGroup) *experimentSplit { return &v.split }

var ExperimentIncludeSessionsForTest = experimentIncludeSessions

var ExperimentKindOfForTest = experimentKindOf

type ExperimentLabelReadForTest = experimentLabelRead

type ExperimentLabelsReadForTest = experimentLabelsRead

const ExperimentListingCompleteForTest = experimentListingComplete

type ExperimentMeasurementErrorFieldsForTest struct {
	Hours *string
}

type ExperimentMeasurementErrorForTest = experimentMeasurementError

var ExperimentMemberForTest = experimentMember

var ExperimentMembershipReasonForTest = experimentMembershipReason

type ExperimentMergeAnswerFieldsForTest struct {
	Facts []telemetry.ExperimentMergeFact
	Since time.Time
	Until time.Time
}

type ExperimentMergeAnswerForTest = experimentMergeAnswer

const ExperimentMergeProofForTest = experimentMergeProof

const ExperimentMergeUnknownForTest = experimentMergeUnknown

var ExperimentMergesOfForTest = experimentMergesOf

var ExperimentMilliBoundForTest = experimentMilliBound

var ExperimentMillisecondsForTest = experimentMilliseconds

const ExperimentNoIDForTest = experimentNoID

const ExperimentNoLeanOrRocqFileForTest = experimentNoLeanOrRocqFile

var ExperimentNotesForTest = experimentNotes

var ExperimentOfLabelForTest = experimentOfLabel

var ExperimentOrderRolesForTest = experimentOrderRoles

var ExperimentOthersOfForTest = experimentOthersOf

const ExperimentPagesAtOnceForTest = experimentPagesAtOnce

type ExperimentPagesReadForTest = experimentPagesRead

var ExperimentPartsOfForTest = experimentPartsOf

type ExperimentPartsReadForTest = experimentPartsRead

var ExperimentPerProofOfForTest = experimentPerProofOf

type ExperimentPieceForTest = experimentPiece

const ExperimentPieceMaxForTest = experimentPieceMax

func ExperimentPieceSinceForTest(v *experimentPiece) time.Time { return v.since }

func ExperimentPieceUntilForTest(v *experimentPiece) time.Time { return v.until }

var ExperimentReadFailureForTest = experimentReadFailure

var ExperimentReadingAppendPagesForTest = (*experimentReading).appendPages

var ExperimentReadingDiscardMeasurementsForTest = (*experimentReading).discardMeasurements

func ExperimentReadingExactForTest(v *experimentReading) *bool { return &v.exact }

func ExperimentReadingExactHoursForTest(v *experimentReading) *[]telemetry.ExperimentPublishedHours {
	return &v.exactHours
}

var ExperimentReadingFailExactHoursForTest = (*experimentReading).failExactHours

var ExperimentReadingFailMeasurementsForTest = (*experimentReading).failMeasurements

type ExperimentReadingFieldsForTest struct {
	Credited          bool
	Exact             bool
	ExactHours        []telemetry.ExperimentPublishedHours
	ExactHoursAt      time.Time
	From              time.Time
	HeldHoursAt       time.Time
	MeasurementErrors map[experimentSessionKey]experimentMeasurementError
	PagesRead         int
	Sums              []telemetry.ExperimentSessionSum
	Ties              []telemetry.ExperimentSessionTie
	To                time.Time
	WithheldPages     int
}

type ExperimentReadingForTest = experimentReading

func ExperimentReadingHeldHoursAtForTest(v *experimentReading) *time.Time { return &v.heldHoursAt }

var ExperimentReadingMatchesCreditedMeasurementsForTest = (*experimentReading).matchesCreditedMeasurements

var ExperimentReadingPageSummaryForTest = experimentReading.pageSummary

func ExperimentReadingPagesReadForTest(v *experimentReading) *int { return &v.pagesRead }

func ExperimentReadingSumsForTest(v *experimentReading) *[]telemetry.ExperimentSessionSum {
	return &v.sums
}

func ExperimentReadingTiesForTest(v *experimentReading) *[]telemetry.ExperimentSessionTie {
	return &v.ties
}

const ExperimentRecordNotConfiguredForTest = experimentRecordNotConfigured

type ExperimentRecordReadForTest = experimentRecordRead

type ExperimentRoleReadForTest = experimentRoleRead

type ExperimentSelectionFieldsForTest struct {
	Keys []string
}

type ExperimentSelectionForTest = experimentSelection

type ExperimentSessionKeyFieldsForTest struct {
	Host string
	ID   string
}

type ExperimentSessionKeyForTest = experimentSessionKey

type ExperimentSessionReadForTest = experimentSessionRead

type ExperimentSourceReadForTest = experimentSourceRead

var ExperimentSourceReadsForTest = experimentSourceReads

type ExperimentSourcesReadForTest = experimentSourcesRead

var ExperimentSplitAddSumForTest = (*experimentSplit).addSum

var ExperimentSplitCheckPrecisionForTest = (*experimentSplit).checkPrecision

func ExperimentSplitDurationsImpreciseForTest(v *experimentSplit) bool { return v.durationsImprecise }

type ExperimentSplitFieldsForTest struct {
	FirstHour time.Time
	Hours     uint64
	Published time.Time
}

type ExperimentSplitForTest = experimentSplit

func ExperimentSplitHoursIncompleteForTest(v *experimentSplit) bool { return v.hoursIncomplete }

var ExperimentSumsOfForTest = experimentSumsOf

func ExperimentSumsOrderForTest(v *experimentSums) []experimentSessionKey { return v.order }

var ExperimentSumsRoleReadsForTest = (*experimentSums).roleReads

var ExperimentSumsSessionReadsForTest = (*experimentSums).sessionReads

func ExperimentSumsTotalForTest(v *experimentSums) *experimentGroup { return &v.total }

type ExperimentToolReadForTest = experimentToolRead

// ExperimentTotalsOfForTest is the window's totals and cost, as the item route sends them.
func ExperimentTotalsOfForTest(group *experimentGroup, unavailable *string) (experimentTotalRead, experimentCostRead, *string) {
	return experimentTotalsOf(group, unavailable, experimentWindowCostTooLarge)
}

// ExperimentUSDForTest is a pico-dollar cost as Dispatch sends it, rounded once to micro-dollars.
func ExperimentUSDForTest(pico *big.Int) *float64 { return experimentDollars(experimentMicroUSD(pico)) }

type ExperimentWindowReadForTest = experimentWindowRead

func NewExperimentGradeAnswerForTest(f ExperimentGradeAnswerFieldsForTest) *experimentGradeAnswer {
	return &experimentGradeAnswer{facts: f.Facts, since: f.Since, until: f.Until}
}

func NewExperimentGradeReadForTest(f ExperimentGradeReadFieldsForTest) *experimentGradeRead {
	return &experimentGradeRead{answers: f.Answers, reason: f.Reason}
}

func NewExperimentMeasurementErrorForTest(f ExperimentMeasurementErrorFieldsForTest) *experimentMeasurementError {
	return &experimentMeasurementError{hours: f.Hours}
}

func NewExperimentMergeAnswerForTest(f ExperimentMergeAnswerFieldsForTest) *experimentMergeAnswer {
	return &experimentMergeAnswer{facts: f.Facts, since: f.Since, until: f.Until}
}

func NewExperimentReadingForTest(f ExperimentReadingFieldsForTest) *experimentReading {
	return &experimentReading{
		credited:          f.Credited,
		exact:             f.Exact,
		exactHours:        f.ExactHours,
		exactHoursAt:      f.ExactHoursAt,
		from:              f.From,
		heldHoursAt:       f.HeldHoursAt,
		measurementErrors: f.MeasurementErrors,
		pagesRead:         f.PagesRead,
		sums:              f.Sums,
		ties:              f.Ties,
		to:                f.To,
		withheldPages:     f.WithheldPages,
	}
}

func NewExperimentSelectionForTest(f ExperimentSelectionFieldsForTest) *experimentSelection {
	return &experimentSelection{keys: f.Keys}
}

func NewExperimentSessionKeyForTest(f ExperimentSessionKeyFieldsForTest) *experimentSessionKey {
	return &experimentSessionKey{host: f.Host, id: f.ID}
}

func NewExperimentSplitForTest(f ExperimentSplitFieldsForTest) *experimentSplit {
	return &experimentSplit{firstHour: f.FirstHour, hours: f.Hours, published: f.Published}
}

func ServerExperimentGradesReadForTest(s *server, ctx context.Context, project, id string, from, to time.Time,
) (experimentGradesRead, experimentSourceRead) {
	grades, source, _ := s.experimentGradesRead(ctx, project, id, from, to, func() error { return nil })
	return grades, source
}

var ServerExperimentRecordForTest = (*server).experimentRecord

var ServerReadExperimentPageForTest = (*server).readExperimentPage
