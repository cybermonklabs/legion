//go:build testhooks

package api

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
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

var BuildGoingAPIForTest = buildGoingAPI

var GoingAgentReadRouteForTest = goingAgentReadRoute

var GoingMountedForTest = goingMounted

var GoingAPIArmMemberForTest = goingAPIArmMember

var GoingAPIServedForTest = goingAPIServed

var GoingReadSourcesForTest = goingReadSources

func GoingUndoRefusalsForTest(route core.ApiRoute) []apicode.Code {
	p, facts := mountedPolicy(route), routeFactsOf(route)
	return slices.Concat(handlerOnlyRefusalCodes(p, facts), operationCodes(p, facts), platform.SlowWriteLayerCodes(), []apicode.Code{apicode.DatabaseUnavailable})
}

var ServerAutoReviewOptInForTest = func(s *server, row goingplan.Row) string {
	return apigoing.Of(s.Server).AutoReviewOptIn(row)
}

func ServerGoingAPIForTest(v *server) goingapi.Catalogue { return v.GoingAPI }

func ServerGoingTurnLimitForTest(v *server) *time.Duration { return &v.GoingTurnLimit }

func ServerAgentReadingForTest(v *server) *goingkit.AgentReadQueue { return &v.AgentReading }

var ServerCancelGoingRunForTest = func(s *server, arg0 context.Context, arg1, arg2 string) (time.Time, error) {
	return apigoing.ServerCancelGoingRunForTest(&apigoing.Server{Server: s.Server}, arg0, arg1, arg2)
}

var ServerConfirmGoingSignInOnForTest = func(s *server, ctx context.Context, q core.Queryer, grant core.GoingGrant) error {
	return apigoing.Of(s.Server).ConfirmGoingSignInOn(ctx, q, grant)
}

var ServerCreateGoingRequestV2ForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&apigoing.Server{Server: s.Server}).CreateGoingRequestV2(arg0, arg1)
}

var ServerGoingGrantCallerOnForTest = func(s *server, ctx context.Context, q core.Queryer, run string, leaseEnds time.Time, hold bool) (core.ResolvedCaller, error) {
	return apigoing.Of(s.Server).GoingGrantCallerOn(ctx, q, run, leaseEnds, hold)
}

var ServerGoingPlanReaderForTest = func(s *server, ctx context.Context, q core.Queryer, person model.Actor) (*apigoing.PlanBackend, error) {
	return apigoing.Of(s.Server).GoingPlanReader(ctx, q, person)
}

var ServerGoingRunSightsForTest = func(s *server, ctx context.Context, reader model.Actor, runs []string) (map[string]apigoing.GoingRunSightForTest, error) {
	return apigoing.Of(s.Server).GoingRunSights(ctx, reader, runs)
}

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerHiddenSourcesForTest = func(s *server, ctx context.Context, reader model.Actor, wanted apigoing.GoingSourcesForTest) (apigoing.GoingSourcesForTest, error) {
	return apigoing.Of(s.Server).HiddenSources(ctx, reader, wanted)
}

var ServerHidesRunWordsForTest = func(s *server, ctx context.Context, reader model.Actor, run string) (bool, error) {
	return apigoing.Of(s.Server).HidesRunWords(ctx, reader, run)
}

var ServerHoldShortCardForTest = func(s *server, arg0 context.Context, arg1 context.CancelCauseFunc, arg2 apigoing.GoingRequest) *duty.Hold {
	return (&apigoing.Server{Server: s.Server}).HoldShortCard(arg0, arg1, arg2)
}

func ServerNewIssueOverrideForTest(v *server) *atomic.Pointer[core.NewIssueSettings] {
	return &v.Hooks.NewIssueOverride
}

var ServerReadFirstLineForTest = func(s *server, arg0 context.Context, reader model.Actor, arg1 changeplan.Decide, arg2 changeplan.Request) apigoing.GoingLineForTest {
	return apigoing.ServerReadFirstLineForTest(&apigoing.Server{Server: s.Server}, arg0, reader, arg1, arg2)
}

var ServerReadGoingRequestForTest = func(s *server, arg0 context.Context, arg1 string, arg2 model.Actor) (apigoing.GoingRequest, error) {
	return (&apigoing.Server{Server: s.Server}).ReadGoingRequest(arg0, arg1, arg2)
}

var ServerReadGoingStreamAtForTest = func(s *server, arg0 context.Context, arg1 string, arg2 int, arg3 *time.Time) ([]core.GoingEvent, apigoing.GoingRunState, error) {
	return (&apigoing.Server{Server: s.Server}).ReadGoingStreamAt(arg0, arg1, arg2, arg3)
}

var ServerServeAgentReadForTest = func(s *server, ctx context.Context, caller core.ResolvedCaller, path string) agentwire.CallAnswer {
	return apigoing.Of(s.Server).ServeAgentRead(ctx, caller, path)
}

func ServerKeepUnchangedGoingUndoForTest(v *server, ctx context.Context, mutation *core.GoingRouteMutation) error {
	return apigoing.ServerKeepUnchangedGoingUndoForTest(&apigoing.Server{Server: v.Server}, ctx, mutation)
}
