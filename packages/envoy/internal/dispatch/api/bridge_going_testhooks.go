//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

func ServerGoingTurnLimitForTest(v *server) *time.Duration { return &v.GoingTurnLimit }

func ServerAgentReadsForTest(v *server) *http.Handler { return &v.AgentReads }

var ServerConfirmGoingSignInOnForTest = func(s *server, ctx context.Context, q core.Queryer, grant core.GoingGrant) error {
	return apigoing.Of(s.Server).ConfirmGoingSignInOn(ctx, q, grant)
}

var ServerCreateGoingRequestV2ForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&apigoing.Server{Server: s.Server}).CreateGoingRequestV2(arg0, arg1)
}

var ServerGoingCandidateReadForTest = func(s *server, arg0 context.Context, arg1 core.GoingDoer, arg2 model.Actor, arg3 string, arg4 json.RawMessage) (agentwire.CallAnswer, error) {
	return (&apigoing.Server{Server: s.Server}).GoingCandidateRead(arg0, arg1, arg2, arg3, arg4)
}

var ServerGoingGrantCallerOnForTest = func(s *server, ctx context.Context, q core.Queryer, run string, budgetEnds time.Time, hold bool) (core.ResolvedCaller, error) {
	return apigoing.Of(s.Server).GoingGrantCallerOn(ctx, q, run, budgetEnds, hold)
}

var ServerGoingPeopleCandidatesForTest = func(s *server, arg0 context.Context, arg1 core.GoingDoer, arg2 string, arg3 int) (agentwire.CallAnswer, error) {
	return (&apigoing.Server{Server: s.Server}).GoingPeopleCandidates(arg0, arg1, arg2, arg3)
}

var ServerGoingPlanReaderForTest = func(s *server, ctx context.Context, q core.Queryer, person model.Actor) (*apigoing.PlanBackend, error) {
	return apigoing.Of(s.Server).GoingPlanReader(ctx, q, person)
}

var ServerGoingReadCandidatesForTest = func(s *server, arg0 context.Context, arg1 core.GoingDoer, arg2 string, arg3 json.RawMessage, arg4 func([]string) (map[string]bool, error)) (agentwire.CallAnswer, error) {
	return (&apigoing.Server{Server: s.Server}).GoingReadCandidates(arg0, arg1, arg2, arg3, arg4)
}

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerHoldShortCardForTest = func(s *server, arg0 context.Context, arg1 context.CancelCauseFunc, arg2 apigoing.GoingRequest) *duty.Hold {
	return (&apigoing.Server{Server: s.Server}).HoldShortCard(arg0, arg1, arg2)
}

var ServerReadGoingRequestForTest = func(s *server, arg0 context.Context, arg1 string, arg2 model.Actor) (apigoing.GoingRequest, error) {
	viewer, err := access.Resolve(arg0, s.Deps.Store.Pool, arg2)
	if err != nil {
		return apigoing.GoingRequest{}, err
	}
	return (&apigoing.Server{Server: s.Server}).ReadGoingRequest(arg0, arg1, arg2, viewer)
}

var ServerReadGoingStreamAtForTest = func(s *server, arg0 context.Context, arg1 string, arg2 int, arg3 *time.Time) ([]core.GoingEvent, apigoing.GoingRunState, error) {
	return (&apigoing.Server{Server: s.Server}).ReadGoingStreamAt(arg0, arg1, arg2, arg3)
}

func ServerKeepUnchangedGoingUndoForTest(v *server, ctx context.Context, mutation *core.GoingRouteMutation) error {
	return apigoing.ServerKeepUnchangedGoingUndoForTest(&apigoing.Server{Server: v.Server}, ctx, mutation)
}
