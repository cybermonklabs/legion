package api

import (
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:       http.MethodGet,
	Pattern:      "/api/v1/issues/{key}/messages/{id}",
	Caller:       callerRule{Kind: callerSignedIn},
	Sight:        sightPath,
	Description:  "Read one message with its deliveries and replies.",
	Handler:      (*server).getMessage,
	Successor:    deletedFor(http.MethodGet, "/messages/{id}"),
	ID:           &idRoute{Kind: "message", WithinIssue: true, NotFound: apicode.NotFound},
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the message and its replies as they stood at the cut, each with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape:        routeShape{Status: http.StatusOK, Response: messageRead{}, Params: asOfQuery{}},
	AbsentFields: slices.Concat(asof.MessageFields("/message"), asof.MessageFields("/replies/*")),
})
