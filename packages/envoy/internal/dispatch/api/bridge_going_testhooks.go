//go:build testhooks

package api

import (
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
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

var BuildGoingAPIForTest = buildGoingAPI

type CreateGoingRequestInputForTest = createGoingRequestInput

var EdgeFamiliesForTest = edgeFamilies

var ErrGoingRunGoneForTest = errGoingRunGone

var GoingAgentReadRouteForTest = goingAgentReadRoute

var GoingAPIArmMemberForTest = goingAPIArmMember

var GoingAPIServedForTest = goingAPIServed

const GoingCallSlotsForTest = goingCallSlots

var GoingCancelEndingsForTest = goingCancelEndings

const GoingCancelStoppedForTest = goingCancelStopped

type GoingCancellationForTest = goingCancellation

type GoingCapabilityForTest = goingCapability

const GoingEventsAfterForTest = goingEventsAfter

var GoingHitOfForTest = goingHitOf

var GoingLaterWriterAmongForTest = goingLaterWriterAmong

type GoingLineForTest = goingLine

type GoingLineInputForTest = goingLineInput

var GoingNamedIssuesForTest = goingNamedIssues

var GoingReadSourcesForTest = goingReadSources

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

const GoingSentNotUndoneWordsForTest = goingSentNotUndoneWords

const GoingStreamPollForTest = goingStreamPoll

type GoingToolRouteForTest = goingToolRoute

func GoingUndoRefusalsForTest(route core.ApiRoute) []apicode.Code {
	p, facts := mountedPolicy(route), routeFactsOf(route)
	return slices.Concat(handlerOnlyRefusalCodes(p, facts), operationCodes(p, facts), slowWriteLayerCodes(), []apicode.Code{apicode.DatabaseUnavailable})
}

func GoingUnwrittenKindsForTest() []string { return slices.Clone(goingUnwrittenKinds) }

var KeptGoingFieldForTest = keptGoingField

var ServerAutoReviewOptInForTest = (*server).AutoReviewOptIn

func ServerGoingAPIForTest(v *server) goingapi.Catalogue { return v.GoingAPI }

func ServerGoingTurnLimitForTest(v *server) *time.Duration { return &v.GoingTurnLimit }

var GoingToolRoutesForTest = goingToolRoutes

var GoingToolsLeftOutForTest = goingToolsLeftOut

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

func PlannedStepBodyOfForTest(v plannedStep) []byte { return v.body }

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

var ReferenceReadRoutesForTest = referenceReadRoutes

var ReleaseShortCardForTest = releaseShortCard

func ServerAgentReadingForTest(v *server) *core.AgentReadQueue { return &v.AgentReading }

var ServerCancelGoingRunForTest = (*server).cancelGoingRun

var ServerConfirmGoingSignInOnForTest = (*server).ConfirmGoingSignInOn

var ServerCreateGoingRequestV2ForTest = (*server).createGoingRequestV2

var ServerGoingGrantCallerOnForTest = (*server).GoingGrantCallerOn

var ServerGoingPlanReaderForTest = (*server).GoingPlanReader

var ServerGoingRunSightsForTest = (*server).GoingRunSights

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerHiddenSourcesForTest = (*server).HiddenSources

var ServerHidesRunWordsForTest = (*server).HidesRunWords

var ServerHoldShortCardForTest = (*server).holdShortCard

func ServerNewIssueOverrideForTest(v *server) *atomic.Pointer[core.NewIssueSettings] {
	return &v.Hooks.NewIssueOverride
}

var ServerReadFirstLineForTest = (*server).readFirstLine

var ServerReadGoingRequestForTest = (*server).readGoingRequest

var ServerReadGoingStreamAtForTest = (*server).readGoingStreamAt

var ServerServeAgentReadForTest = (*server).ServeAgentRead

var V2DecoderArmOfForTest = (*v2Decoder).armOf
