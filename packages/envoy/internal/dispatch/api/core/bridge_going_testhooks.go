//go:build testhooks

package core

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentFrameCodesForTest = agentFrameCodes

var AgentListenerEndForTest = (*AgentListener).end

var AgentListenerClaimForTest = (*AgentListener).claim

var AgentListenerClaimOneForTest = (*AgentListener).claimOne

func AgentListenerDecisionTimeForTest(v *AgentListener) *time.Duration { return &v.DecisionTime }

var AgentListenerRecordReadForTest = (*AgentListener).recordRead

var ServeGoingWriteForTest = (*Server).serveGoingWrite

var AgentListenerCallForTest = (*AgentListener).call

var AgentListenerFramesForTest = (*AgentListener).frames

func AgentListenerCallTimeForTest(v *AgentListener) *time.Duration { return &v.callTime }

var AgentListenerHelloForTest = (*AgentListener).hello

func AgentListenerLeaseSlotsForTest(v *AgentListener) *atomic.Int64 { return &v.leaseSlots }

var AgentListenerRenewForTest = (*AgentListener).renew

var AgentListenerStepForTest = (*AgentListener).step

func AgentListenerWgForTest(v *AgentListener) *sync.WaitGroup { return &v.wg }

type AgentResponseForTest = AgentResponse

const AutoReviewYesForTest = autoReviewYes

func CallerKindFactsPersonsOwnSignInOfForTest(v CallerKindFacts) bool { return v.PersonsOwnSignIn }

const ChangeEarlierTurnsForTest = goingEarlierTurns

const GoingApproverAutoReviewForTest = goingApproverAutoReview

var GoingAutoReviewQuestionsForTest = goingAutoReviewQuestions

type GoingAutoReviewStateForTest = goingAutoReviewState

type GoingAutoReviewTurnForTest = goingAutoReviewTurn

var GoingAutoReviewVerdictForTest = goingAutoReviewVerdict

var GoingAutoReviewWordsForTest = goingAutoReviewWords

const GoingClaimWaitForTest = goingClaimWait

var GoingAutoReviewAskedForTest = goingAutoReviewAsked

// GoingPlanAsReadForTest is plan with the titles and the names that NameRows reads for its rows,
// taken from titles and people in place of the database.
func GoingPlanAsReadForTest(plan goingplan.Plan, titles, people map[string]string) goingplan.Plan {
	keys, logins := goingPlanNamed(plan)
	plan.Titles, plan.People = map[string]string{}, map[string]string{}
	for _, key := range keys {
		if title, found := titles[key]; found {
			plan.Titles[key] = title
		}
	}
	for _, login := range logins {
		if name, found := people[login]; found {
			plan.People[login] = name
		}
	}
	return plan
}

func GoingRowEventsForTest(ctx context.Context, s *Server, q store.Queryer, row goingplan.Row, login string) ([]model.Event, error) {
	call, _, err := s.goingRowCall(row)
	if err != nil {
		return nil, err
	}
	listed, err := goingRowEvents(row, call, login, goingRowLookupsOn(ctx, q))
	events := make([]model.Event, 0, len(listed))
	for _, one := range listed {
		events = append(events, one.event)
	}
	return events, err
}

const GoingRowMovedWordsForTest = goingRowMovedWords

const GoingDocumentMovedWordsForTest = goingDocumentMovedWords

const GoingRowUnknownWordsForTest = goingRowUnknownWords

var GoingRowWordsForTest = goingRowWords

const ReviewAgentSessionForTest = reviewAgentSession

const ReviewOtherHolderForTest = reviewOtherHolder

const ReviewAlwaysWaitsForTest = reviewAlwaysWaits

const ReviewAskedForTest = reviewAsked

const ReviewNeedsForTest = reviewNeeds

const ReviewNotAskedForTest = reviewNotAsked

const ReviewTextForTest = reviewText

const ReviewUnsureForTest = reviewUnsure

var ServerSerializeGoingWritesForTest = (*Server).serializeGoingWrites

var CheckGoingArgumentsForTest = CheckGoingArguments

var GoingCLIOnlyForTest = GoingCLIOnly

func GoingAnswerItemsErrForTest(v *goingAnswerItems) error { return v.err }

func GoingAnswerTextForTest(field string) bool { return goingAnswerText[field] }

var GoingIdentityNamesForTest = goingIdentityNames

type GoingAnswerItemsFieldsForTest struct {
	Ctx    context.Context
	Q      Queryer
	Reader any
	Sees   []byte
}

const GoingCallTimeForTest = GoingCallTime

var GoingEndReasonForTest = GoingEndReason

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantMembershipEndedForTest = goingGrantMembershipEnded

const GoingGrantTokenRevokedForTest = goingGrantTokenRevoked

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

func GoingReadRowsOwnForTest(v *GoingReadRows) bool { return v.own }

func GoingReadRowsUnheldForTest(v *GoingReadRows) bool { return v.unheld }

var GoingReadSourcesByHandForTest = goingReadSourcesByHand

const GoingRenewWaitForTest = goingRenewWait

const GoingReplyFrameForTest = GoingReplyFrame

var GoingRequestBodyForTest = GoingRequestBody

const GoingRowRefusedWordsForTest = goingRowRefusedWords

const GoingRowUnwrittenWordsForTest = goingRowUnwrittenWords

const GoingRowUntriedWordsForTest = goingRowUntriedWords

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

var ServerGoingRowCheckRefusalForTest = (*Server).goingRowCheckRefusal

const GoingWordsHiddenForTest = GoingWordsHidden

func NewGoingReadRowsForTest(f GoingReadRowsFieldsForTest) *GoingReadRows {
	return &GoingReadRows{events: f.Events, id: f.Id, issueQuery: f.IssueQuery, item: f.Item, kind: f.Kind, nothing: f.Nothing,
		open: f.Open, own: f.Own, projects: f.Projects, replies: f.Replies, unheld: f.Unheld}
}

func NewGoingSourceForTest(f GoingSourceFieldsForTest) *goingSource {
	return &goingSource{id: f.Id, kind: f.Kind}
}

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

var GoingRowPartsForTest = goingRowParts

const GoingPartShapeForTest = goingPartShape

const GoingPartWordsForTest = goingPartWords

const GoingPartPlacedForTest = goingPartPlaced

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

const GoingGrantTokenForTest = goingGrantToken

func GoingWorkerErrorForTest(call, run string, err error) *apirefusal.AgentRefusal {
	return (&Server{}).GoingWorkerError(call, run, err)
}

func NewGoingAnswerItemsForTest(f GoingAnswerItemsFieldsForTest) *goingAnswerItems {
	return &goingAnswerItems{ctx: f.Ctx, q: f.Q, reader: f.Reader, sees: f.Sees}
}
