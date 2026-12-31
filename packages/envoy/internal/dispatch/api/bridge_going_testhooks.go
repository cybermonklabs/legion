//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	apiMoveHttp "net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

var GoingAgentReadRouteForTest = goingAgentReadRoute

var GoingAPIArmMemberForTest = goingAPIArmMember

var GoingAPIServedForTest = goingAPIServed

var GoingCancelEndingsForTest = goingCancelEndings

const GoingCancelStoppedForTest = goingCancelStopped

type GoingCapabilityForTest = goingCapability

var GoingLaterWriterAmongForTest = goingLaterWriterAmong

type GoingLineForTest = goingLine

type GoingLineInputForTest = goingLineInput

var GoingReadSourcesForTest = goingReadSources

type GoingRunRefusedFieldsForTest struct {
	Key   string
	Login string
}

type GoingRunRefusedKeyForTest = goingRunRefusedKey

const GoingSentNotUndoneWordsForTest = goingSentNotUndoneWords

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

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

func PlannedStepBodyOfForTest(v plannedStep) []byte { return v.body }

func ServerAgentReadingForTest(v *server) *core.AgentReadQueue { return &v.AgentReading }

var ServerCancelGoingRunForTest = (*server).cancelGoingRun

var ServerConfirmGoingSignInOnForTest = (*server).ConfirmGoingSignInOn

var ServerCreateGoingRequestV2ForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request) {
	(&apigoing.Server{Server: apiMoveServer.Server}).CreateGoingRequestV2(arg0, arg1)
}

var ServerGoingGrantCallerOnForTest = (*server).GoingGrantCallerOn

var ServerGoingPlanReaderForTest = (*server).GoingPlanReader

var ServerGoingRunSightsForTest = (*server).GoingRunSights

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerHiddenSourcesForTest = (*server).HiddenSources

var ServerHidesRunWordsForTest = (*server).HidesRunWords

var ServerHoldShortCardForTest = func(apiMoveServer *server, arg0 context.Context, arg1 context.CancelCauseFunc, arg2 apigoing.GoingRequest) *duty.Hold {
	return (&apigoing.Server{Server: apiMoveServer.Server}).HoldShortCard(arg0, arg1, arg2)
}

func ServerNewIssueOverrideForTest(v *server) *atomic.Pointer[core.NewIssueSettings] {
	return &v.Hooks.NewIssueOverride
}

var ServerReadFirstLineForTest = (*server).readFirstLine

var ServerReadGoingRequestForTest = func(apiMoveServer *server, arg0 context.Context, arg1 string) (apigoing.GoingRequest, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).ReadGoingRequest(arg0, arg1)
}

var ServerReadGoingStreamAtForTest = func(apiMoveServer *server, arg0 context.Context, arg1 string, arg2 int, arg3 *time.Time) ([]apiMoveCore.GoingEvent, apigoing.GoingRunState, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).ReadGoingStreamAt(arg0, arg1, arg2, arg3)
}

var ServerServeAgentReadForTest = (*server).ServeAgentRead

var V2DecoderArmOfForTest = (*v2Decoder).armOf
