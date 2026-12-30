//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	apiMoveHttp "net/http"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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

type GoingRunRefusedFieldsForTest struct {
	Key   string
	Login string
}

type GoingRunRefusedKeyForTest = goingRunRefusedKey

type GoingToolRouteForTest = goingToolRoute

func ServerGoingTurnLimitForTest(v *server) *time.Duration { return &v.GoingTurnLimit }

var GoingToolRoutesForTest = goingToolRoutes

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

func PlannedStepBodyOfForTest(v plannedStep) []byte { return v.body }

func ServerAgentReadsForTest(v *server) *http.Handler { return &v.AgentReads }

var ServerConfirmGoingSignInOnForTest = (*server).ConfirmGoingSignInOn

var ServerCreateGoingRequestV2ForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request) {
	(&apigoing.Server{Server: apiMoveServer.Server}).CreateGoingRequestV2(arg0, arg1)
}

var ServerGoingCandidateReadForTest = func(apiMoveServer *server, arg0 context.Context, arg1 apiMoveCore.GoingDoer, arg2 model.Actor, arg3 string, arg4 json.RawMessage) (agentwire.CallAnswer, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).GoingCandidateRead(arg0, arg1, arg2, arg3, arg4)
}

var ServerGoingGrantCallerOnForTest = (*server).GoingGrantCallerOn

var ServerGoingPeopleCandidatesForTest = func(apiMoveServer *server, arg0 context.Context, arg1 apiMoveCore.GoingDoer, arg2 string, arg3 int) (agentwire.CallAnswer, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).GoingPeopleCandidates(arg0, arg1, arg2, arg3)
}

var ServerGoingPlanReaderForTest = (*server).GoingPlanReader

var ServerGoingReadCandidatesForTest = func(apiMoveServer *server, arg0 context.Context, arg1 apiMoveCore.GoingDoer, arg2 string, arg3 json.RawMessage, arg4 func([]string) (map[string]bool, error)) (agentwire.CallAnswer, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).GoingReadCandidates(arg0, arg1, arg2, arg3, arg4)
}

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerHoldShortCardForTest = func(apiMoveServer *server, arg0 context.Context, arg1 context.CancelCauseFunc, arg2 apigoing.GoingRequest) *duty.Hold {
	return (&apigoing.Server{Server: apiMoveServer.Server}).HoldShortCard(arg0, arg1, arg2)
}

var ServerReadGoingRequestForTest = func(apiMoveServer *server, arg0 context.Context, arg1 string) (apigoing.GoingRequest, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).ReadGoingRequest(arg0, arg1)
}

var ServerReadGoingStreamAtForTest = func(apiMoveServer *server, arg0 context.Context, arg1 string, arg2 int, arg3 *time.Time) ([]apiMoveCore.GoingEvent, apigoing.GoingRunState, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).ReadGoingStreamAt(arg0, arg1, arg2, arg3)
}

var ServerRecordGoingSourcesForTest = func(apiMoveServer *server, arg0 context.Context, arg1 string, arg2 []going.Hit, arg3 map[string]going.Body, arg4 []string) error {
	return (&apigoing.Server{Server: apiMoveServer.Server}).RecordGoingSources(arg0, arg1, arg2, arg3, arg4)
}

var V2DecoderArmOfForTest = (*v2Decoder).armOf
