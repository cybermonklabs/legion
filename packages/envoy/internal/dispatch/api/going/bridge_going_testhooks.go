//go:build testhooks

package going

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var AgentFrameCodesForTest = agentFrameCodes

var AgentListenerCallForTest = (*AgentListener).call

func AgentListenerCallTimeForTest(v *AgentListener) *time.Duration { return &v.callTime }

func AgentListenerCallsForTest(v *AgentListener) *duty.Work { return &v.calls }

var AgentListenerClaimForTest = (*AgentListener).claim

var AgentListenerClaimOneForTest = (*AgentListener).claimOne

func AgentListenerDecisionTimeForTest(v *AgentListener) *time.Duration { return &v.DecisionTime }

var AgentListenerEndForTest = (*AgentListener).end

var AgentListenerFramesForTest = (*AgentListener).frames

var AgentListenerHelloForTest = (*AgentListener).hello

func AgentListenerLeaseSlotsForTest(v *AgentListener) *atomic.Int64 { return &v.leaseSlots }

// AgentListenerRecordReadForTest records into sources what the read of path answered, as
// plannerRead records a leased run's read, without its refusal of a source it cannot name.
func AgentListenerRecordReadForTest(v *AgentListener, ctx context.Context, sources *goingSourceList, reader model.Actor, before model.Viewer, path string, answer agentwire.CallAnswer) error {
	read, mentioned, err := v.readSources(ctx, reader, before, path, answer, sources.offer)
	if err != nil {
		return err
	}
	sources.record(read, mentioned...)
	return nil
}

var AgentListenerRenewForTest = (*AgentListener).renew

func AgentListenerSlotsForTest(v *AgentListener) chan struct{} { return v.Slots }

var AgentListenerStepForTest = (*AgentListener).step

var AutoReviewSightForTest = autoReviewSight

var AutoReviewStoppedWorkForTest = autoReviewStoppedWork

var AutoReviewStoredEffectsForTest = autoReviewStoredEffects

const AutoReviewYesForTest = autoReviewYes

const ChangeEarlierTurnsForTest = goingEarlierTurns

type CreateGoingRequestInputForTest = createGoingRequestInput

var ErrGoingRunGoneForTest = errGoingRunGone

func GoingAgentResponseBodyForTest(v *goingAgentResponse) *bytes.Buffer { return &v.body }

type GoingAgentResponseForTest = goingAgentResponse

func GoingAnswerItemsErrForTest(v *goingAnswerItems) error { return v.err }

func GoingAnswerTextForTest(field string) bool { return goingAnswerText[field] }

type GoingApprovalModeForTest = goingApprovalMode

const GoingApproverAutoReviewForTest = goingApproverAutoReview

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

var GoingAutoReviewQuestionsForTest = goingAutoReviewQuestions

type GoingAutoReviewStateForTest = goingAutoReviewState

type GoingAutoReviewTurnForTest = goingAutoReviewTurn

var GoingAutoReviewVerdictForTest = goingAutoReviewVerdict

var GoingAutoReviewWordsForTest = goingAutoReviewWords

const GoingBoundContinueForTest = goingBoundContinue

var GoingCLIOnlyForTest = GoingCLIOnly

const GoingCallSlotsForTest = goingCallSlots

const GoingCallTimeForTest = GoingCallTime

var GoingCancelEndingsForTest = goingCancelEndings

const GoingCancelStoppedForTest = goingCancelStopped

type GoingCancellationForTest = goingCancellation

type GoingCapabilityForTest = goingCapability

const GoingClaimWaitForTest = goingClaimWait

type GoingConversationForTest = goingConversation

type GoingConversationReadForTest = goingConversationRead

func GoingConversationReadGoingConversationForTest(v *goingConversationRead) goingConversation {
	return v.goingConversation
}

const GoingDocumentMovedWordsForTest = goingDocumentMovedWords

var GoingEndReasonForTest = GoingEndReason

const GoingEventsAfterForTest = goingEventsAfter

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantMembershipEndedForTest = goingGrantMembershipEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

const GoingGrantSourceLostForTest = goingGrantSourceLost

const GoingGrantTokenRevokedForTest = goingGrantTokenRevoked

const GoingHeldBesideForTest = goingHeldBeside

const GoingHeldByKeyForTest = goingHeldByKey

const GoingHeldBySubjectForTest = goingHeldBySubject

var GoingHitOfForTest = goingHitOf

var GoingIdentityNamesForTest = func(path string, answer []byte) []string {
	_, names := goingAnswerRead(answer, path != goingProjectList)
	return names
}

var GoingLaterWriterAmongForTest = goingLaterWriterAmong

type GoingLineForTest = goingLine

type GoingLineInputForTest = goingLineInput

var GoingNamedIssuesForTest = goingNamedIssues

func GoingNodeRuleHolderForTest(v *goingNodeRule) string { return v.holder }

func GoingNodeRuleOpenForTest(v *goingNodeRule) string { return v.open }

func GoingNodeRuleSourceForTest(v *goingNodeRule) string { return v.source }

func GoingNodeRuleUnknownForTest(v *goingNodeRule) string { return v.unknown }

var GoingNodeRulesForTest = goingNodeRules

var GoingOneOfArgumentsForTest = goingOneOfArguments

const GoingPartPlacedForTest = goingPartPlaced

const GoingPartShapeForTest = goingPartShape

const GoingPartWordsForTest = goingPartWords

const GoingPlanSummaryWordsForTest = GoingPlanSummaryWords

const GoingPlannerDecisionTimeForTest = goingPlannerDecisionTime

var GoingPublicAddressForTest = goingPublicAddress

var GoingReadRowsOfForTest = goingReadRowsOf

var GoingReadSourcesByHandForTest = goingReadSourcesByHand

const GoingRenewWaitForTest = goingRenewWait

const GoingReplyFrameForTest = GoingReplyFrame

var GoingRequestBodyForTest = GoingRequestBody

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

var GoingRowPartsForTest = goingRowParts

const GoingRowBegunWordsForTest = goingRowBegunWords

const GoingRowRefusedWordsForTest = goingRowRefusedWords

const GoingRowSignInWordsForTest = goingRowSignInWords

const GoingRowUnknownWordsForTest = goingRowUnknownWords

const GoingRowUnwrittenWordsForTest = goingRowUnwrittenWords

const GoingAnswerLostWordsForTest = goingAnswerLostWords

var GoingRowWordsForTest = goingRowWords

var GoingRunIsTheCallersForTest = GoingRunIsTheCallers

const GoingRunLeaseForTest = goingRunLease

const GoingRunWindowForTest = goingRunWindow

var GoingRunLiveForTest = goingRunLive

var GoingRunRenewalForTest = goingRunRenewal

var GoingOverdueRunsForTest = goingOverdueRuns

var GoingRequestReadForTest = goingRequestRead

var GoingLeaseEndForTest = goingLeaseEnd

var RenewGoingRunForTest = renewGoingRun

type GoingRunSightForTest = goingRunSight

func GoingRunSightHiddenForTest(v *goingRunSight) bool { return v.Hidden }

func GoingRunSightListedForTest(v *goingRunSight) bool { return v.Listed }

func GoingRunSightMadeFromForTest(v *goingRunSight) goingSources { return v.madeFrom }

var GoingRunStateOfForTest = goingRunStateOf

type GoingRunWithPlanForTest = goingRunWithPlan

var GoingRunsPastTheHourForTest = goingRunsPastTheHour

const GoingSentNotUndoneWordsForTest = goingSentNotUndoneWords

const GoingMadeNotUndoneWordsForTest = goingMadeNotUndoneWords

const GoingKeptNotUndoneWordsForTest = goingKeptNotUndoneWords

type GoingSourceFieldsForTest struct {
	Id   string
	Kind string
}

var GoingSourceListAllForTest = (*goingSourceList).all

type GoingSourceListForTest = goingSourceList

type GoingSourcesForTest = goingSources

var GoingSourcesReadFromForTest = goingSources.readFrom

const GoingStreamPollForTest = goingStreamPoll

var GoingToolsLeftOutForTest = GoingToolsLeftOut

func GoingUnwrittenKindsForTest() []string { return slices.Clone(goingUnwrittenKinds) }

const GoingWebReadTimeForTest = goingWebReadTime

func GoingWebReaderAdmitForTest(v *GoingWebReader) *goingWebAdmit { return &v.admit }

var GoingWebReaderReadForTest = GoingWebReader.read

const GoingWordsHiddenForTest = GoingWordsHidden

func GoingWorkerErrorForTest(call, run string, err error) *apirefusal.AgentRefusal {
	return Of(&core.Server{}).GoingWorkerError(call, run, err)
}

var KeptGoingFieldForTest = keptGoingField

func NewGoingAnswerItemsForTest(f core.GoingAnswerItemsFieldsForTest) *goingAnswerItems {
	return &goingAnswerItems{ctx: f.Ctx, q: f.Q, reader: f.Reader, sees: f.Sees}
}

func NewGoingSourceForTest(f GoingSourceFieldsForTest) *goingSource {
	return &goingSource{id: f.Id, kind: f.Kind}
}

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

var ReleaseShortCardForTest = releaseShortCard

const ReviewAgentSessionForTest = reviewAgentSession

const ReviewAlwaysWaitsForTest = reviewAlwaysWaits

const ReviewAskedForTest = reviewAsked

const ReviewNeedsForTest = reviewNeeds

const ReviewNotAskedForTest = reviewNotAsked

const ReviewOtherHolderForTest = reviewOtherHolder

const ReviewTextForTest = reviewText

const ReviewUnsureForTest = reviewUnsure

var RunsMadeFromForTest = runsMadeFrom

var ServeGoingWriteForTest = func(s *core.Server, ctx context.Context, caller core.ResolvedCaller, call goingplan.Call, header http.Header, atCommit store.BeforeCommit) (agentwire.CallAnswer, apicode.Code, http.Header) {
	return Of(s).serveGoingWrite(ctx, caller, call, header, atCommit)
}

var ServerCancelGoingRunForTest = (*Server).cancelGoingRun

var ServerConfirmGoingApprovalForTest = func(s *core.Server, ctx context.Context, q core.Queryer, run string, plan int, login string) error {
	return Of(s).confirmGoingApproval(ctx, q, run, plan, login)
}

var ServerGoingRowCheckRefusalForTest = func(s *core.Server, run, reason string, err error) *apirefusal.AgentRefusal {
	return Of(s).goingRowCheckRefusal(run, reason, err)
}

var ServerNamesSeenForTest = (*Server).namesSeen

var ServerReadFirstLineForTest = (*Server).readFirstLine

var ServerSerializeGoingWritesForTest = func(s *core.Server, ctx context.Context, id string) (release func(), err error) {
	return Of(s).serializeGoingWrites(ctx, id)
}

const SourceAskForTest = sourceAsk

const SourceCommentForTest = sourceComment

const SourceDocumentForTest = sourceDocument

const SourceMessageForTest = sourceMessage

const SourceOpenForTest = sourceOpen

const SourceOwnForTest = sourceOwn

const SourcePersonForTest = sourcePerson

const SourceProjectForTest = sourceProject

type GoingRunResultsFieldsForTest struct {
	Blocks      []any
	Read, Drawn bool
}

// GoingStoredAnswerForTest is goingStoredAnswer for a run whose results are f and an answer that
// names no item.
func GoingStoredAnswerForTest(text string, f GoingRunResultsFieldsForTest) (string, error) {
	return goingStoredAnswer(text, &goingRunResults{blocks: f.Blocks, read: f.Read, drawn: f.Drawn}, &goingAnswerItems{})
}

var ServerKeepUnchangedGoingUndoForTest = (*Server).keepUnchangedGoingUndo

const SourceSessionForTest = sourceSession
