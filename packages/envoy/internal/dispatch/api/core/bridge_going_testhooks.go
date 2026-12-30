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

var AgentListenerWorkChangeForTest = (*AgentListener).workChange

type AgentResponseForTest = AgentResponse

var AutoReviewOperationWaitsForTest = autoReviewOperationWaits

const AutoReviewYesForTest = autoReviewYes

const ChangeOnlyReplyForTest = changeOnlyReply

type ChangeWorkFieldsForTest struct {
	A   *AgentListener
	Run agentwire.ClaimedRun
}

var ChangeWorkReadForTest = (*changeWork).read

var ChangeWorkReplyForTest = (*changeWork).reply

var ChangeWorkRecordReadForTest = (*changeWork).recordRead

var ChangeWorkShowForTest = (*changeWork).show

func ChangeWorkSourcesForTest(v *changeWork) *goingSourceList { return &v.sources }

var CheckGoingArgumentsForTest = CheckGoingArguments

const GoingApproverAutoReviewForTest = goingApproverAutoReview

var GoingAutoReviewQuestionsForTest = goingAutoReviewQuestions

type GoingAutoReviewStateForTest = goingAutoReviewState

type GoingAutoReviewTurnForTest = goingAutoReviewTurn

var GoingAutoReviewVerdictForTest = goingAutoReviewVerdict

var GoingAutoReviewWordsForTest = goingAutoReviewWords

var GoingCLIOnlyForTest = GoingCLIOnly

func GoingAnswerItemsErrForTest(v *goingAnswerItems) error { return v.err }

type GoingAnswerItemsFieldsForTest struct {
	Ctx    context.Context
	Q      Queryer
	Reader any
	Sees   []byte
}

var GoingBarCallerForTest = GoingBarCaller

const GoingCallTimeForTest = GoingCallTime

type GoingDocumentBaseForTest = goingDocumentBase

const GoingEarlierTurnsForTest = goingEarlierTurns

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

var GoingReviewRowWordsForTest = goingReviewRowWords

type GoingRosterForTest = goingRoster

var GoingRowCheckRefusalForTest = goingRowCheckRefusal

const GoingRowRefusedWordsForTest = goingRowRefusedWords

const GoingRowUnwrittenWordsForTest = goingRowUnwrittenWords

func GoingRunSightHiddenForTest(v *goingRunSight) bool { return v.Hidden }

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

const ReviewAgentSessionForTest = reviewAgentSession

const ReviewAlwaysWaitsForTest = reviewAlwaysWaits

const ReviewAskedForTest = reviewAsked

const ReviewNeedsForTest = reviewNeeds

const ReviewNotAskedForTest = reviewNotAsked

const ReviewTextForTest = reviewText

const ReviewUnsureForTest = reviewUnsure

const SourceProjectForTest = sourceProject

var WithoutWordsForTest = WithoutWords

func NewGoingAnswerItemsForTest(f GoingAnswerItemsFieldsForTest) *goingAnswerItems {
	return &goingAnswerItems{ctx: f.Ctx, q: f.Q, reader: f.Reader, sees: f.Sees}
}

var PlanBackendAskForTest = (*PlanBackend).ask
