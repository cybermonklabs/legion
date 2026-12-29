package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/asks/{id}"),
		Description: "Read one ask, as the lists of asks answer it, with the block position of its anchor. " + core.AskRowText +
			" Its thread's claimant is the session holding its issue's claim and route its issue's route, whom a person's " +
			"answer and replies also reach, and route_holder the session that route reaches now, live or one that has " +
			"missed its heartbeats (route_status holder_unresponsive): the session itself or " +
			"the role's holder; each is null when absent, route_holder also when nobody holds the route or the Envoy " +
			"listener did not answer, and all are null on a project document's ask. 404 ASK_NOT_FOUND for an id no ask has.",
		Handler:  (&server{Server: s}).getAskV2,
		Resource: "asks", Kind: routing.KindItem, Key: "{id}",
		Query:       askReadV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.AskV2{}},
		IDs:         v2AskIDs(),
		Authorities: []routing.AuthorityRule{core.AskMarkAuthority},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.AskMissingRefusal, core.ActingSessionMismatchRefusal},
	}
})
