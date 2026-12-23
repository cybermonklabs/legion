package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/messages/{id}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Read one message with its deliveries and replies.",
	Handler:     (*server).getMessage,
	Successor:   deletedFor(http.MethodGet, "/messages/{id}"),
	ID:          &idRoute{Kind: "message", WithinIssue: true, NotFound: apicode.NotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the message and its replies as they stood at the cut, each with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape:       routeShape{Status: http.StatusOK, Response: messageRead{}, Params: asOfQuery{}},
	// A post gives no ask's wording: a comment gives only the id of the ask whose thread holds it,
	// and the text of the block that a reply names, a part of an ask too, is left out at every cut.
	AbsentFields: slices.Concat(asof.MessageFields("/message"), asof.MessageFields("/replies/*")),
})
