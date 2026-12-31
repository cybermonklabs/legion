//go:build testhooks

package core

import (
	"context"

	"time"

	"github.com/sjawhar/envoy/going/agentwire"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentListenerClaimChangeForTest = (*AgentListener).claimChange

var AgentListenerEndForTest = (*AgentListener).end

var AgentListenerClaimForTest = (*AgentListener).claim

var AgentListenerClaimOneForTest = (*AgentListener).claimOne

func AgentListenerDecisionTimeForTest(v *AgentListener) *time.Duration { return &v.decisionTime }

var AgentListenerHoldChangeForTest = (*AgentListener).holdChange

var AgentListenerPlanChangesForTest = (*AgentListener).planChanges

func AgentListenerRowTimeForTest(v *AgentListener) *time.Duration { return &v.rowTime }

func AgentListenerRunTimeForTest(v *AgentListener) *time.Duration { return &v.runTime }

func AgentListenerCallTimeForTest(v *AgentListener) *time.Duration { return &v.callTime }

var AgentListenerWorkChangeForTest = (*AgentListener).workChange

type AgentResponseForTest = AgentResponse

var ServerSerializeGoingWritesForTest = (*Server).serializeGoingWrites

const AutoReviewYesForTest = autoReviewYes

func CallerKindFactsPersonsOwnSignInOfForTest(v CallerKindFacts) bool { return v.PersonsOwnSignIn }

const ChangeEarlierTurnsForTest = goingEarlierTurns

const ChangeOnlyReplyForTest = changeOnlyReply

type ChangeWorkFieldsForTest struct {
	A   *AgentListener
	Run agentwire.ClaimedRun
}

type ChangeWorkForTest = changeWork

var ChangeWorkReadForTest = (*changeWork).read

var ChangeWorkReplyForTest = (*changeWork).reply

var ChangeWorkRecordReadForTest = (*changeWork).recordRead

var ChangeWorkRequestForTest = (*changeWork).request

var ChangeWorkRetriedForTest = (*changeWork).retried

var ChangeWorkShowForTest = (*changeWork).show

func ChangeWorkSourcesForTest(v *changeWork) *goingSourceList { return &v.sources }

const GoingApproverAutoReviewForTest = goingApproverAutoReview

func GoingAnswerItemsErrForTest(v *goingAnswerItems) error { return v.err }

func GoingAnswerTextForTest(field string) bool { return goingAnswerText[field] }

func GoingAnswerReferenceForTest(field string) bool { return goingAnswerReferences[field] }

var GoingIdentityNamesForTest = goingIdentityNames

type GoingAnswerItemsFieldsForTest struct {
	Ctx    context.Context
	Q      Queryer
	Reader any
	Sees   []byte
}

var GoingAutoReviewQuestionsForTest = goingAutoReviewQuestions

type GoingAutoReviewStateForTest = goingAutoReviewState

type GoingAutoReviewTurnForTest = goingAutoReviewTurn

var GoingAutoReviewVerdictForTest = goingAutoReviewVerdict

var GoingAutoReviewWordsForTest = goingAutoReviewWords

var GoingBarCallerForTest = GoingBarCaller

var GoingBarCallerForTest = GoingBarCaller

const GoingCallTimeForTest = GoingCallTime

var GoingEndReasonForTest = GoingEndReason

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

const GoingGrantSourceLostForTest = goingGrantSourceLost

var GoingOneOfArgumentsForTest = goingOneOfArguments

const GoingPlanSummaryWordsForTest = GoingPlanSummaryWords

func GoingReadRowsNothingForTest(v *goingReadRows) bool { return v.nothing }

func GoingReadRowsUnheldForTest(v *goingReadRows) bool { return v.unheld }

var GoingReadSourcesForTest = goingReadSources

const GoingReplyFrameForTest = GoingReplyFrame

var GoingRequestBodyForTest = GoingRequestBody

type GoingRosterForTest = goingRoster

var GoingRowCheckRefusalForTest = goingRowCheckRefusal

const GoingRowMovedWordsForTest = goingRowMovedWords

const GoingRowRefusedWordsForTest = goingRowRefusedWords

const GoingRowUnknownWordsForTest = goingRowUnknownWords

const GoingRowUnwrittenWordsForTest = goingRowUnwrittenWords

func GoingRunSightHiddenForTest(v *goingRunSight) bool { return v.Hidden }

var GoingRowWordsForTest = goingRowWords

func GoingRunSightListedForTest(v *goingRunSight) bool { return v.Listed }

func GoingRunSightMadeFromForTest(v *goingRunSight) goingSources { return v.madeFrom }

type GoingSourceFieldsForTest struct {
	Id   string
	Kind string
}

var GoingSourceListAllForTest = (*goingSourceList).all

type GoingSourcesForTest = goingSources

var GoingSourcesReadFromForTest = goingSources.readFrom

func NewChangeWorkForTest(f ChangeWorkFieldsForTest) *changeWork {
	return &changeWork{a: f.A, run: f.Run}
}

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}

var ServerChangePlannerForTest = (*Server).changePlanner

var ServerConfirmGoingApprovalForTest = (*Server).confirmGoingApproval

const GoingWordsHiddenForTest = GoingWordsHidden

func NewGoingSourceForTest(f GoingSourceFieldsForTest) *goingSource {
	return &goingSource{id: f.Id, kind: f.Kind}
}

const QuestionReadToolForTest = questionReadTool

func QuestionWorkAForTest(v *QuestionWork) *AgentListener { return v.a }

var QuestionWorkRequestForTest = (*QuestionWork).request

var QuestionWorkRetriedForTest = (*QuestionWork).retried

func QuestionWorkRunForTest(v *QuestionWork) agentwire.ClaimedRun { return v.run }

func QuestionWorkChangeWorkForTest(v *QuestionWork) *changeWork { return v.changeWork }

const SourceProjectForTest = sourceProject

var WithoutWordsForTest = WithoutWords

func NewPlanBackendForTest(f PlanBackendFieldsForTest) *PlanBackend {
	return &PlanBackend{Writer: f.Writer, Holders: f.Holders}
}

func NewPlanHolderForTest(f PlanHolderFieldsForTest) *PlanHolder {
	return &PlanHolder{judged: f.Judged, err: f.Err}
}

var PlanBackendClaimPermittedForTest = (*PlanBackend).claimPermitted

type PlanBackendFieldsForTest struct {
	Writer  IssueWriter
	Holders map[string]PlanHolder
}

type PlanHolderFieldsForTest struct {
	Judged Judgement
	Err    error
}

func NewGoingAnswerItemsForTest(f GoingAnswerItemsFieldsForTest) *goingAnswerItems {
	return &goingAnswerItems{ctx: f.Ctx, q: f.Q, reader: f.Reader, sees: f.Sees}
}

var PlanBackendAskForTest = (*PlanBackend).ask

const ReviewAgentSessionForTest = reviewAgentSession

const ReviewAlwaysWaitsForTest = reviewAlwaysWaits

const ReviewAskedForTest = reviewAsked

const ReviewNeedsForTest = reviewNeeds

const ReviewNotAskedForTest = reviewNotAsked

const ReviewTextForTest = reviewText

const ReviewUnsureForTest = reviewUnsure
