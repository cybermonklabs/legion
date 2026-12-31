//go:build testhooks

package core

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentListenerClaimChangeForTest = (*AgentListener).claimChange

var AgentListenerEndForTest = (*AgentListener).end

var AgentListenerClaimForTest = (*AgentListener).claim

var AgentListenerClaimOneForTest = (*AgentListener).claimOne

func AgentListenerDecisionTimeForTest(v *AgentListener) *time.Duration { return &v.DecisionTime }

var AgentListenerHoldChangeForTest = (*AgentListener).holdChange

var AgentListenerPlanChangesForTest = (*AgentListener).planChanges

var AgentListenerRecordReadForTest = (*AgentListener).recordRead

var AgentListenerCallForTest = (*AgentListener).call

var AgentListenerFramesForTest = (*AgentListener).frames

func AgentListenerCallTimeForTest(v *AgentListener) *time.Duration { return &v.callTime }

var AgentListenerHelloForTest = (*AgentListener).hello

func AgentListenerLeaseSlotsForTest(v *AgentListener) *atomic.Int64 { return &v.leaseSlots }

var AgentListenerRenewForTest = (*AgentListener).renew

func AgentListenerRowTimeForTest(v *AgentListener) *time.Duration { return &v.rowTime }

func AgentListenerRunTimeForTest(v *AgentListener) *time.Duration { return &v.runTime }

var AgentListenerStepForTest = (*AgentListener).step

func AgentListenerWgForTest(v *AgentListener) *sync.WaitGroup { return &v.wg }

var AgentListenerWorkChangeForTest = (*AgentListener).workChange

type AgentResponseForTest = AgentResponse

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

var ChangeWorkRecordReadForTest = (*changeWork).recordRead

var ChangeWorkReplyForTest = (*changeWork).reply

var ChangeWorkRequestForTest = (*changeWork).request

var ChangeWorkRetriedForTest = (*changeWork).retried

var ChangeWorkShowForTest = (*changeWork).show

func ChangeWorkSourcesForTest(v *changeWork) *goingSourceList { return &v.sources }

const GoingApproverAutoReviewForTest = goingApproverAutoReview

var GoingAutoReviewQuestionsForTest = goingAutoReviewQuestions

type GoingAutoReviewStateForTest = goingAutoReviewState

type GoingAutoReviewTurnForTest = goingAutoReviewTurn

var GoingAutoReviewVerdictForTest = goingAutoReviewVerdict

var GoingAutoReviewWordsForTest = goingAutoReviewWords

var GoingReadSourcesForTest = goingReadSources

const GoingRowMovedWordsForTest = goingRowMovedWords

const GoingRowUnknownWordsForTest = goingRowUnknownWords

var GoingRowWordsForTest = goingRowWords

func NewChangeWorkForTest(f ChangeWorkFieldsForTest) *changeWork {
	return &changeWork{a: f.A, run: f.Run}
}

func QuestionWorkAForTest(v *QuestionWork) *AgentListener { return v.a }

func QuestionWorkChangeWorkForTest(v *QuestionWork) *changeWork { return v.changeWork }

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

var ServerChangePlannerForTest = (*Server).changePlanner

var ServerSerializeGoingWritesForTest = (*Server).serializeGoingWrites

var CheckGoingArgumentsForTest = CheckGoingArguments

var GoingCLIOnlyForTest = GoingCLIOnly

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

var GoingBarCallerForTest = GoingBarCaller

const GoingCallTimeForTest = GoingCallTime

type GoingDocumentBaseForTest = goingDocumentBase

var GoingEndReasonForTest = GoingEndReason

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

const GoingGrantSourceLostForTest = goingGrantSourceLost

const GoingHeldBesideForTest = goingHeldBeside

const GoingHeldByKeyForTest = goingHeldByKey

const GoingHeldBySubjectForTest = goingHeldBySubject

func GoingNodeRuleHolderForTest(v *goingNodeRule) string { return v.holder }

func GoingNodeRuleOpenForTest(v *goingNodeRule) string { return v.open }

func GoingNodeRuleSourceForTest(v *goingNodeRule) string { return v.source }

func GoingNodeRuleUnknownForTest(v *goingNodeRule) string { return v.unknown }

var GoingNodeRulesForTest = goingNodeRules

var GoingOneOfArgumentsForTest = goingOneOfArguments

const GoingPlanSummaryWordsForTest = GoingPlanSummaryWords

var GoingPublicAddressForTest = goingPublicAddress

type GoingReadRowsFieldsForTest struct {
	Events     bool
	Id         string
	IssueQuery string
	Item       string
	Kind       string
	Nothing    bool
	Open       bool
	Own        bool
	Projects   bool
	Replies    string
	Unheld     bool
}

func GoingReadRowsNothingForTest(v *GoingReadRows) bool { return v.nothing }

var GoingReadRowsOfForTest = goingReadRowsOf

func GoingReadRowsOpenForTest(v *GoingReadRows) bool { return v.open }

func GoingReadRowsUnheldForTest(v *GoingReadRows) bool { return v.unheld }

var GoingReadSourcesByHandForTest = goingReadSourcesByHand

const GoingRenewWaitForTest = goingRenewWait

const GoingReplyFrameForTest = GoingReplyFrame

var GoingRequestBodyForTest = GoingRequestBody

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

type GoingSourceListForTest = goingSourceList

type GoingSourcesForTest = goingSources

var GoingSourcesReadFromForTest = goingSources.readFrom

const GoingWebReadTimeForTest = goingWebReadTime

func GoingWebReaderAdmitForTest(v *GoingWebReader) *goingWebAdmit { return &v.admit }

var GoingWebReaderReadForTest = GoingWebReader.read

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}

var ServerConfirmGoingApprovalForTest = (*Server).confirmGoingApproval

const GoingWordsHiddenForTest = GoingWordsHidden

func NewGoingReadRowsForTest(f GoingReadRowsFieldsForTest) *GoingReadRows {
	return &GoingReadRows{events: f.Events, id: f.Id, issueQuery: f.IssueQuery, item: f.Item, kind: f.Kind, nothing: f.Nothing,
		open: f.Open, own: f.Own, projects: f.Projects, replies: f.Replies, unheld: f.Unheld}
}

func NewGoingSourceForTest(f GoingSourceFieldsForTest) *goingSource {
	return &goingSource{id: f.Id, kind: f.Kind}
}

const QuestionReadToolForTest = questionReadTool

const SourceAskForTest = sourceAsk

const SourceCommentForTest = sourceComment

const SourceDocumentForTest = sourceDocument

const SourceMessageForTest = sourceMessage

const SourceOpenForTest = sourceOpen

const SourceOwnForTest = sourceOwn

const SourcePersonForTest = sourcePerson

const SourceProjectForTest = sourceProject

const SourceSessionForTest = sourceSession

var RunsMadeFromForTest = runsMadeFrom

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

var AgentListenerReadPathForTest = (*AgentListener).readPath

func AgentListenerSlotsForTest(v *AgentListener) chan struct{} { return v.Slots }

type AgentReadQueueForTest = AgentReadQueue

func AgentReadQueueMuForTest(v *AgentReadQueue) *sync.Mutex { return &v.mu }

func AgentReadQueueServingForTest(v *AgentReadQueue) int { return v.serving }

var AgentReadQueueTakeForTest = (*AgentReadQueue).take

func AgentReadQueueWaitingForTest(v *AgentReadQueue) []chan struct{} { return v.waiting }

type GoingAgentResponseForTest = goingAgentResponse

func GoingAgentResponseBodyForTest(v *goingAgentResponse) *bytes.Buffer { return &v.body }

const GoingBoundContinueForTest = goingBoundContinue

const GoingGrantIAPForTest = goingGrantIAP

var GoingWorkerErrorForTest = goingWorkerError

func NewGoingAnswerItemsForTest(f GoingAnswerItemsFieldsForTest) *goingAnswerItems {
	return &goingAnswerItems{ctx: f.Ctx, q: f.Q, reader: f.Reader, sees: f.Sees}
}

var PlanBackendAskForTest = (*PlanBackend).ask
