//go:build testhooks

package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentListenerClaimOneForTest = (*AgentListener).claimOne

func AgentListenerSForTest(v *AgentListener) *server { return v.s }

type AgentResponseForTest = agentResponse

var CheckGoingArgumentsForTest = checkGoingArguments

type CreateGoingRequestInputForTest = createGoingRequestInput

type DeciderFieldsForTest struct {
	Model   agentloop.Model
	Timeout time.Duration
}

var EdgeFamiliesForTest = edgeFamilies

var ErrGoingRunGoneForTest = errGoingRunGone

var GoingBarCallerForTest = goingBarCaller

const GoingCallTimeForTest = goingCallTime

type GoingCancellationForTest = goingCancellation

type GoingCatalogueBodyForTest = goingCatalogueBody

type GoingContextInputForTest = goingContextInput

type GoingDocumentBaseForTest = goingDocumentBase

const GoingEventsAfterForTest = goingEventsAfter

type GoingGrantEndedForTest = goingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

const GoingGrantTokenExpiredForTest = goingGrantTokenExpired

const GoingGrantTokenRevokedForTest = goingGrantTokenRevoked

var GoingHitOfForTest = goingHitOf

var GoingKeepLinkWordsForTest = goingKeepLinkWords

var GoingNamedIssuesForTest = goingNamedIssues

const GoingReplyFrameForTest = goingReplyFrame

type GoingRosterForTest = goingRoster

var GoingRowlessRunsForTest = goingRowlessRuns

var GoingRunIsTheCallersForTest = goingRunIsTheCallers

type GoingRunRefusedFieldsForTest struct {
	Key   string
	Login string
}

type GoingRunRefusedKeyForTest = goingRunRefusedKey

var GoingRunStateOfForTest = goingRunStateOf

type GoingRunWithPlanForTest = goingRunWithPlan

var GoingRunsPastTheHourForTest = goingRunsPastTheHour

const GoingStreamPollForTest = goingStreamPoll

type GoingToolRouteForTest = goingToolRoute

var GoingToolRoutesForTest = goingToolRoutes

var GoingToolsLeftOutForTest = goingToolsLeftOut

var GoingVisibilityActorForTest = goingVisibilityActor

const HiddenAncestorForTest = hiddenAncestor

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{model: f.Model, timeout: f.Timeout}
}

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

var ReadIssuePriorityStandingForTest = readIssuePriorityStanding

func ServerAgentReadsForTest(v *server) *http.Handler { return &v.agentReads }

var ServerConfirmGoingSignInOnForTest = (*server).confirmGoingSignInOn

var ServerCreateGoingRequestV2ForTest = (*server).createGoingRequestV2

var ServerGoingCandidateReadForTest = (*server).goingCandidateRead

func ServerGoingForTest(v *server) GoingCatalogue { return v.going }

var ServerGoingGrantCallerForTest = (*server).goingGrantCaller

var ServerGoingGrantCallerOnForTest = (*server).goingGrantCallerOn

var ServerGoingPeopleCandidatesForTest = (*server).goingPeopleCandidates

var ServerGoingReadCandidatesForTest = (*server).goingReadCandidates

func ServerGoingV2ForTest(v *server) GoingCatalogue { return v.goingV2 }

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.goingWrites }

var ServerReadGoingRequestForTest = (*server).readGoingRequest

var ServerReadGoingStreamAtForTest = (*server).readGoingStreamAt

var ServerRecordGoingSourcesForTest = (*server).recordGoingSources
