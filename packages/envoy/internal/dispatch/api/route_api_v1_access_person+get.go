package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/access/person",
	Auth:        authBearer,
	Description: "Read the member kind of the person named by ?person=. Only a verified service account listed in DISPATCH_ACCESS_ACCOUNTS can read this answer. Other authenticated callers receive 403 ACCESS_ACCOUNT_REQUIRED. A missing person parameter is 400 INVALID_QUERY.",
	Handler:     (*server).getPersonAccessAnswer,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.PersonAnswer{}, Params: personAccessAnswerParams{}},
})
