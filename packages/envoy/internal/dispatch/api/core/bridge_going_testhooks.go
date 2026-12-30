//go:build testhooks

package core

import (
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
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

const ChangeOnlyReplyForTest = changeOnlyReply

type ChangeWorkFieldsForTest struct {
	A   *AgentListener
	Run agentwire.ClaimedRun
}

const ChangeRefusedReplyForTest = changeRefusedReply

var ChangeWorkReadForTest = (*changeWork).read

var ChangeWorkReadForTest = (*changeWork).read

var ChangeWorkReplyForTest = (*changeWork).reply

var ChangeWorkRecordReadForTest = (*changeWork).recordRead

var ChangeWorkShowForTest = (*changeWork).show

func ChangeWorkSourcesForTest(v *changeWork) *goingSourceList { return &v.sources }

var CheckGoingArgumentsForTest = CheckGoingArguments

var ErrGoingMutationForTest = ErrGoingMutation

const GoingCallTimeForTest = GoingCallTime

type GoingDocumentBaseForTest = goingDocumentBase

const GoingDocumentClosedForTest = GoingDocumentClosed

const GoingDocumentGoneForTest = GoingDocumentGone

const GoingDocumentRetiredForTest = GoingDocumentRetired

var GoingEndReasonForTest = goingEndReason

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

const GoingGrantSourceLostForTest = goingGrantSourceLost

var GoingKeepLinkWordsForTest = goingKeepLinkWords

var GoingMadeDocumentForTest = goingMadeDocument

type GoingMutationKeyForTest = goingMutationKey

var GoingOnProjectForTest = GoingOnProject

const GoingPlanSummaryWordsForTest = GoingPlanSummaryWords

func GoingReadRowsNothingForTest(v *goingReadRows) bool { return v.nothing }

func GoingReadRowsUnheldForTest(v *goingReadRows) bool { return v.unheld }

var GoingReadSourcesForTest = goingReadSources

const GoingReplyFrameForTest = GoingReplyFrame

type GoingRosterForTest = goingRoster

type GoingRouteMutationFieldsForTest struct {
	Item         string
	MadeDocument *goingplan.Effect
	Post         string
}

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

var GoingValueForTest = GoingValue

var GoingVisibilityActorForTest = goingVisibilityActor

func NewChangeWorkForTest(f ChangeWorkFieldsForTest) *changeWork {
	return &changeWork{a: f.A, run: f.Run}
}

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}

var ServerChangePlannerForTest = (*Server).changePlanner

var ServerConfirmGoingApprovalForTest = (*Server).confirmGoingApproval

const GoingWordsHiddenForTest = GoingWordsHidden

func NewGoingRouteMutationForTest(f GoingRouteMutationFieldsForTest) *GoingRouteMutation {
	return &GoingRouteMutation{Item: f.Item, MadeDocument: f.MadeDocument, post: f.Post}
}

func NewGoingSourceForTest(f GoingSourceFieldsForTest) *goingSource {
	return &goingSource{id: f.Id, kind: f.Kind}
}

const QuestionReadToolForTest = questionReadTool

func QuestionWorkAForTest(v *QuestionWork) *AgentListener { return v.a }

var QuestionWorkRequestForTest = (*QuestionWork).request

var QuestionWorkRetriedForTest = (*QuestionWork).retried

func QuestionWorkRunForTest(v *QuestionWork) agentwire.ClaimedRun { return v.run }

const SourceProjectForTest = sourceProject

var WithoutWordsForTest = WithoutWords
