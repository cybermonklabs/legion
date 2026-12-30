//go:build testhooks

package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AgentListenerSForTest(v *core.AgentListener) *server {
	return func(state *core.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(v.S)
}

type CreateGoingRequestInputForTest = createGoingRequestInput

var EdgeFamiliesForTest = edgeFamilies

var ErrGoingRunGoneForTest = errGoingRunGone

const GoingCallSlotsForTest = goingCallSlots

type GoingCancellationForTest = goingCancellation

type GoingCatalogueBodyForTest = goingCatalogueBody

type GoingContextInputForTest = goingContextInput

const GoingEventsAfterForTest = goingEventsAfter

var GoingHitOfForTest = goingHitOf

var GoingNamedIssuesForTest = goingNamedIssues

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

func ServerGoingTurnLimitForTest(v *server) *time.Duration { return &v.GoingTurnLimit }

var GoingToolRoutesForTest = goingToolRoutes

var GoingToolsLeftOutForTest = goingToolsLeftOut

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

func PlannedStepBodyOfForTest(v plannedStep) []byte { return v.body }

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

var ReleaseShortCardForTest = releaseShortCard

func ServerAgentReadsForTest(v *server) *http.Handler { return &v.AgentReads }

var ServerConfirmGoingSignInOnForTest = (*server).ConfirmGoingSignInOn

var ServerCreateGoingRequestV2ForTest = (*server).createGoingRequestV2

var ServerGoingCandidateReadForTest = (*server).goingCandidateRead

func ServerGoingForTest(v *server) core.GoingCatalogue { return v.Going }

var ServerGoingGrantCallerForTest = (*server).GoingGrantCaller

var ServerGoingGrantCallerOnForTest = (*server).GoingGrantCallerOn

var ServerGoingPeopleCandidatesForTest = (*server).goingPeopleCandidates

var ServerGoingPlanReaderForTest = (*server).GoingPlanReader

var ServerGoingReadCandidatesForTest = (*server).goingReadCandidates

func ServerGoingV2ForTest(v *server) core.GoingCatalogue { return v.GoingV2 }

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerHoldShortCardForTest = (*server).holdShortCard

var ServerReadGoingRequestForTest = (*server).readGoingRequest

var ServerReadGoingStreamAtForTest = (*server).readGoingStreamAt

var ServerRecordGoingSourcesForTest = (*server).recordGoingSources

var V2DecoderArmOfForTest = (*v2Decoder).armOf
