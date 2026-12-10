package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/answers",
	Auth:        authAny,
	Description: "The caller's own answers and replies on asks across issues and project documents, newest first: each row is an answer (the ask.answered event's answer, and whether it is still the ask's current one) or a reply, with the ask's question, state, owner and deep link. Issue rows carry optional project and root keys. Filters combine: repeatable project matches any named project; root matches an issue and its descendants, including their documents; through_token is yes for an agent act, no for the person directly, or a recorded token name; since and until are inclusive RFC 3339 write-time bounds. Pages with limit (1-200, default 50) and offset; {rows, total, limit, offset}.",
	Handler:     (*server).listMyAnswers,
	Successor:   successorIs(http.MethodGet, "/me/answers"),
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: displaymodel.MyAnswersResponse{}, Params: myHistoryQuery{}},
})
