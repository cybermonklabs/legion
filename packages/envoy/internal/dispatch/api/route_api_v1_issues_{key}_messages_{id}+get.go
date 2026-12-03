package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/messages/{id}",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerAsOfShadows},
	Description: "Read one message with its deliveries and replies.",
	Handler:     (*server).getMessage,
	Successor:   deletedFor(http.MethodGet, "/messages/{id}"),
	ID:          &idRoute{Kind: "message", WithinIssue: true, NotFound: apicode.NotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the message and its replies as they stood at the cut, each with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape:       routeShape{Status: http.StatusOK, Response: messageRead{}, Params: asOfQuery{}},
})
