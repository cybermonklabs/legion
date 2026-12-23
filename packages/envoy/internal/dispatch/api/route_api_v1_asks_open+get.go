package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/open",
	Auth:        authAny,
	Sight:       sightUntilPrivate,
	Description: "Open asks in one scope, with counts: ?author_session= for one session's own, or ?project= for every open ask on a project's issues and documents; exactly one is required.",
	Handler:     (*server).listOpenAsks,
	Successor:   successorIs(http.MethodGet, "/asks?state=open"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the asks that were open at the cut. The answer's as_of is the cut, and each age_seconds counts from the cut."},
	Shape:       routeShape{Status: http.StatusOK, Response: openAsksResponse{}, Params: openAsksQuery{}},
	// Each ask the route lists is open at the cut, and the record gives an open ask's wording: the
	// restore writes only an ask whose decision came before the edit it undoes, so it writes an ask
	// open at the cut after the ask's first state event after the cut, which holds the wording then.
	AbsentFields: []asof.AbsentField{
		{Pointer: "/asks/*/waiting_on_person", Reason: asof.ReasonProjectDefault},
	},
})
