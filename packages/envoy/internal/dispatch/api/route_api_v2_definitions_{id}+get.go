package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/definitions/{id}", Caller: callerRule{Kind: callerPerson},
		RefusalForm: RefusalProblem,
		Sight:       sightOwn,
		Read:        readNoHistory,
		Description: "One of the caller's own definitions (POST /definitions). It is defining until the model finishes, " +
			"then defined or failed. The asking session's answer appears once it comes. Another person's definition " +
			"or one that does not exist answers 404 DEFINITION_NOT_FOUND. It needs the person scope.",
		Handler:  s.getDefinition,
		Resource: "definitions", Kind: kindItem, Key: "{id}",
		Shape:    routeShape{Status: http.StatusOK, Response: definitionRead{}},
		IDs:      &idRoute{Reason: "a definition's id: a uuid of one person's definition, of no kind a prefix resolves"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, actingSessionMismatchRefusal, definitionMissingRefusal},
	}
})
