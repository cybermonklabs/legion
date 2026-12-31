//go:build testhooks

package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BuildGoingAPIForTest = buildGoingAPI

type CreateGoingRequestInputForTest = createGoingRequestInput

var EdgeFamiliesForTest = edgeFamilies

var ErrGoingRunGoneForTest = errGoingRunGone

const GoingCallSlotsForTest = goingCallSlots

var GoingAPIArmMemberForTest = goingAPIArmMember

var GoingAPIServedForTest = goingAPIServed

type GoingCancellationForTest = goingCancellation

type GoingCapabilityForTest = goingCapability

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

const GoingSentNotUndoneWordsForTest = goingSentNotUndoneWords

const GoingStreamPollForTest = goingStreamPoll

type GoingToolRouteForTest = goingToolRoute

func ServerGoingTurnLimitForTest(v *server) *time.Duration { return &v.GoingTurnLimit }

var GoingToolRoutesForTest = goingToolRoutes

var GoingToolsLeftOutForTest = goingToolsLeftOut

var KeptGoingFieldForTest = keptGoingField

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

func PlannedStepBodyOfForTest(v plannedStep) []byte { return v.body }

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

var ReleaseShortCardForTest = releaseShortCard

var ServerAutoReviewOptInForTest = (*server).AutoReviewOptIn

var ServerConfirmGoingSignInOnForTest = (*server).ConfirmGoingSignInOn

var ServerCreateGoingRequestV2ForTest = (*server).createGoingRequestV2

func ServerGoingAPIForTest(v *server) goingapi.Catalogue { return v.GoingAPI }

var ServerGoingGrantCallerOnForTest = (*server).GoingGrantCallerOn

var ServerGoingPlanReaderForTest = (*server).GoingPlanReader

var ServerGoingRunSightsForTest = (*server).GoingRunSights

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerHiddenSourcesForTest = (*server).HiddenSources

var ServerHidesRunWordsForTest = (*server).HidesRunWords

var ServerHoldShortCardForTest = (*server).holdShortCard

var ServerReadFirstLineForTest = (*server).readFirstLine

var ServerReadGoingRequestForTest = (*server).readGoingRequest

var ServerReadGoingStreamAtForTest = (*server).readGoingStreamAt
var V2DecoderArmOfForTest = (*v2Decoder).armOf

var ServerServeAgentReadForTest = (*server).ServeAgentRead
