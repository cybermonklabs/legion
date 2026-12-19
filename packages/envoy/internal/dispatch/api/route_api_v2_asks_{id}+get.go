package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/asks/{id}", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/asks/{id}"), "At a cut the route reads the ask at its newest state event at or before the cut, "+
			"and include=thread its thread with the replies, the edits, the answers and the followers that it had then. "+
			"An ask made after the cut is 404 ASK_NOT_FOUND.", "include=mark"),
		Description: "Read one ask, as the lists of asks answer it, with the block position of its anchor. " + askRowText +
			" The thread is omitted unless include=thread is passed explicitly. With include=thread, answers lists " +
			"user-authored answers in write order, oldest first; claimant is the session holding its issue's claim " +
			"and route its issue's route, whom a person's answer and replies also reach; and route_holder is the " +
			"session that route reaches now, live or one that has missed its heartbeats (route_status " +
			"holder_unresponsive): the session itself or the role's holder. Each is null when absent, route_holder " +
			"also when nobody holds the route or the Envoy listener did not answer, and all are null on a project " +
			"document's ask. 404 ASK_NOT_FOUND for an id no ask has.",
		Handler:  s.getAskV2,
		Resource: "asks", Kind: kindItem, Key: "{id}",
		Query:       askReadV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: askV2{}},
		IDs:         v2AskIDs(),
		Authorities: []authorityRule{askMarkAuthority},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, askMissingRefusal, actingSessionMismatchRefusal},
	}
})
