//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	apiMoveHttp "net/http"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AgentListenerSForTest(v *apigoing.AgentListener) *server {
	return func(state *core.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(v.S)
}

<<<<<<< refs/x/p316f
func ServerGoingTurnLimitForTest(v *server) *time.Duration { return &v.GoingTurnLimit }

=======
type GoingRunRefusedFieldsForTest struct {
	Key   string
	Login string
}

type GoingRunRefusedKeyForTest = goingRunRefusedKey

func ServerGoingTurnLimitForTest(v *server) *time.Duration { return &v.GoingTurnLimit }

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

func PlannedStepBodyOfForTest(v plannedStep) []byte { return v.body }

>>>>>>> refs/x/c2real10
func ServerAgentReadsForTest(v *server) *http.Handler { return &v.AgentReads }

var ServerConfirmGoingSignInOnForTest = func(s *server, ctx context.Context, q core.Queryer, grant core.GoingGrant) error {
	return apigoing.Of(s.Server).ConfirmGoingSignInOn(ctx, q, grant)
}

var ServerCreateGoingRequestV2ForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request) {
	(&apigoing.Server{Server: apiMoveServer.Server}).CreateGoingRequestV2(arg0, arg1)
}

var ServerGoingCandidateReadForTest = func(apiMoveServer *server, arg0 context.Context, arg1 apigoing.GoingDoer, arg2 model.Actor, arg3 string, arg4 json.RawMessage) (agentwire.CallAnswer, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).GoingCandidateRead(arg0, arg1, arg2, arg3, arg4)
}

var ServerGoingGrantCallerOnForTest = func(s *server, ctx context.Context, q core.Queryer, run string, budgetEnds time.Time, hold bool) (core.ResolvedCaller, error) {
	return apigoing.Of(s.Server).GoingGrantCallerOn(ctx, q, run, budgetEnds, hold)
}

var ServerGoingPeopleCandidatesForTest = func(apiMoveServer *server, arg0 context.Context, arg1 apigoing.GoingDoer, arg2 string, arg3 int) (agentwire.CallAnswer, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).GoingPeopleCandidates(arg0, arg1, arg2, arg3)
}

var ServerGoingPlanReaderForTest = func(s *server, ctx context.Context, q core.Queryer, person model.Actor) (*apigoing.PlanBackend, error) {
	return apigoing.Of(s.Server).GoingPlanReader(ctx, q, person)
}

var ServerGoingReadCandidatesForTest = func(apiMoveServer *server, arg0 context.Context, arg1 apigoing.GoingDoer, arg2 string, arg3 json.RawMessage, arg4 func([]string) (map[string]bool, error)) (agentwire.CallAnswer, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).GoingReadCandidates(arg0, arg1, arg2, arg3, arg4)
}

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerHoldShortCardForTest = func(apiMoveServer *server, arg0 context.Context, arg1 context.CancelCauseFunc, arg2 apigoing.GoingRequest) *duty.Hold {
	return (&apigoing.Server{Server: apiMoveServer.Server}).HoldShortCard(arg0, arg1, arg2)
}

var ServerReadGoingRequestForTest = func(apiMoveServer *server, arg0 context.Context, arg1 string, arg2 model.Actor) (apigoing.GoingRequest, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).ReadGoingRequest(arg0, arg1, arg2)
}

var ServerReadGoingStreamAtForTest = func(apiMoveServer *server, arg0 context.Context, arg1 string, arg2 int, arg3 *time.Time) ([]apiMoveCore.GoingEvent, apigoing.GoingRunState, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).ReadGoingStreamAt(arg0, arg1, arg2, arg3)
}
