package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/open",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightUntilPrivateForAPI,
	OwnerRules:  []store.OwnerRule{store.OwnerReadsIssueInheritance},
	Description: "Open asks in one scope, with counts: ?author_session= for one session's own, or ?project= for every open ask on a project's issues and documents; exactly one is required.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).listOpenAsks(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/asks?state=open"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route lists the asks that were open at the cut. The answer's as_of is the cut, and each age_seconds counts from the cut."},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: openAsksResponse{}, Params: openAsksQuery{}},
	AbsentFields: []asof.AbsentField{
		{Pointer: "/asks/*/waiting_on_person", Reason: asof.ReasonProjectDefault},
	},
})
