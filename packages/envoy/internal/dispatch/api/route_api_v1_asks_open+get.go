package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/open",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightFiltered,
	OwnerRules:  []store.OwnerRule{store.OwnerReadsIssueInheritance},
	Description: "Open asks in one scope, with counts: ?author_session= for one session's own, or ?project= for every open ask on a project's issues and documents; exactly one is required. " + hiddenSessionReadScope,
	Handler:     (*server).listOpenAsks,
	Successor:   successorIs(http.MethodGet, "/asks?state=open"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the asks that were open at the cut. The answer's as_of is the cut, and each age_seconds counts from the cut."},
	Shape:       routeShape{Status: http.StatusOK, Response: openAsksResponse{}, Params: openAsksQuery{}},
	AbsentFields: []asof.AbsentField{
		{Pointer: "/asks/*/waiting_on_person", Reason: asof.ReasonProjectDefault},
	},
})
