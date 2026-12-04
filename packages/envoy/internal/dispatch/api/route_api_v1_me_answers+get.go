package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/me/answers",
	Auth:    authAny,
	Description: fmt.Sprintf("The caller's own answers and replies on asks across issues and project documents, newest first: each row is an answer (the ask.answered event's answer, and whether it is still the ask's current one) or a reply, with the ask's question, state, owner and deep link; pages with limit (1-%d, default %d) and offset; {rows, total, limit, offset}.",
		myAnswersMaxLimit, myAnswersDefaultLimit) +
		" A row is an answer with current, or a reply. Each row gives the ask's question, kind, state, owner, " +
		"and deep link. An answer row comes from an ask.answered event whose actor is the user named in " +
		fmt.Sprintf("the answer. Restoring an answered block does not add a row. limit is 1 to %d and defaults to %d. ",
			myAnswersMaxLimit, myAnswersDefaultLimit) +
		"offset is a non-negative integer. An invalid limit or offset returns 400 INVALID_QUERY.",
	Handler:     (*server).listMyAnswers,
	Successor:   successorIs(http.MethodGet, "/me/answers"),
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.MyAnswersResponse{}, Params: myAnswersQuery{}},
})
