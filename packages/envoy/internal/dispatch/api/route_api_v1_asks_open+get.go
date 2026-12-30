package api

import (
	"net/http"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/open",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightUntilPrivate,
	Description: "Open asks in one scope, with counts: ?author_session= for one session's own, or ?project= for every open ask on a project's issues and documents; exactly one is required.",
	Handler:     askRoute((*askroutes.Routes).ListOpen),
	Successor:   successorIs(http.MethodGet, "/asks?state=open"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the asks that were open at the cut. The answer's as_of is the cut, and each age_seconds counts from the cut."},
	Shape:       routeShape{Status: http.StatusOK, Response: askroutes.OpenAsksResponse{}, Params: openAsksQuery{}},
	AbsentFields: []asof.AbsentField{
		{Pointer: "/asks/*/waiting_on_person", Reason: asof.ReasonProjectDefault},
	},
})
