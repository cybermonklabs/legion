//go:build testhooks

package api

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CreateGoingRequestInputForTest = createGoingRequestInput

var EdgeFamiliesForTest = edgeFamilies

var ErrGoingRunGoneForTest = errGoingRunGone

var GoingAgentReadRouteForTest = goingAgentReadRoute

const GoingCallSlotsForTest = goingCallSlots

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

func ServerGoingTurnLimitForTest(v *server) *time.Duration { return &v.GoingTurnLimit }

var GoingToolRoutesForTest = goingToolRoutes

var GoingToolsLeftOutForTest = goingToolsLeftOut

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

func PlannedStepBodyOfForTest(v plannedStep) []byte { return v.body }

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

func ServerAgentSocketsForTest(v *server) *atomic.Int64 { return &v.AgentSockets }

var ReleaseShortCardForTest = releaseShortCard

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

var ServerHoldShortCardForTest = (*server).holdShortCard

var ServerKeepRefusedGoingUndoForTest = (*server).keepRefusedGoingUndo

func ServerNewIssueOverrideForTest(v *server) *atomic.Pointer[core.NewIssueSettings] {
	return &v.Hooks.NewIssueOverride
}

var ServerReadFirstLineForTest = (*server).readFirstLine

var ServerReadGoingRequestForTest = (*server).readGoingRequest

var ServerReadGoingStreamAtForTest = (*server).readGoingStreamAt

var ServerRecordGoingSourcesForTest = (*server).recordGoingSources

var V2DecoderArmOfForTest = (*v2Decoder).armOf
