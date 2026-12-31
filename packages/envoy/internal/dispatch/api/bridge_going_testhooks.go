//go:build testhooks

package api

import (
	"net/http"

	"sync/atomic"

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

var GoingAgentReadRouteForTest = goingAgentReadRoute

var GoingCancelEndingsForTest = goingCancelEndings

const GoingCancelStoppedForTest = goingCancelStopped

type GoingCancellationForTest = goingCancellation

type GoingCapabilityForTest = goingCapability

type GoingCatalogueBodyForTest = goingCatalogueBody

const GoingEventsAfterForTest = goingEventsAfter

var GoingHitOfForTest = goingHitOf

type GoingLineForTest = goingLine

type GoingLineInputForTest = goingLineInput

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

const GoingStoppedByPersonForTest = goingStoppedByPerson

const GoingStreamPollForTest = goingStreamPoll

type GoingToolRouteForTest = goingToolRoute

var GoingToolRoutesForTest = goingToolRoutes

var GoingToolsLeftOutForTest = goingToolsLeftOut

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

func PlannedStepBodyOfForTest(v plannedStep) []byte { return v.body }

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

func ServerAgentReadingForTest(v *server) *core.AgentReadQueue { return &v.AgentReading }

func ServerAgentReadsForTest(v *server) *http.Handler { return &v.AgentReads }

func ServerAgentSocketsForTest(v *server) *atomic.Int64 { return &v.AgentSockets }

var ServerCancelGoingRunForTest = (*server).cancelGoingRun

var ServerConfirmGoingSignInOnForTest = (*server).ConfirmGoingSignInOn

var ServerCreateGoingRequestV2ForTest = (*server).createGoingRequestV2

var ServerGoingCandidateReadForTest = (*server).goingCandidateRead

var ServerGoingGrantCallerOnForTest = (*server).GoingGrantCallerOn

var ServerGoingPeopleCandidatesForTest = (*server).goingPeopleCandidates

var ServerGoingPlanReaderForTest = (*server).GoingPlanReader

var ServerGoingReadCandidatesForTest = (*server).goingReadCandidates

var ServerGoingRunSightsForTest = (*server).GoingRunSights

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerHiddenSourcesForTest = (*server).HiddenSources

var ServerHidesRunWordsForTest = (*server).HidesRunWords

var ServerKeepRefusedGoingUndoForTest = (*server).keepRefusedGoingUndo

var ServerReadFirstLineForTest = (*server).readFirstLine

var ServerReadGoingRequestForTest = (*server).readGoingRequest

var ServerReadGoingStreamAtForTest = (*server).readGoingStreamAt

var ServerRecordGoingSourcesForTest = (*server).recordGoingSources

var V2DecoderArmOfForTest = (*v2Decoder).armOf
