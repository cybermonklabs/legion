package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/access/person", Caller: callerRule{Kind: callerAccessAccount, Refusal: apicode.AccessAccountRequired},
		Read:        readNoHistory,
		Description: "Read the member kind of the person named by ?person=. Only a verified service account listed in DISPATCH_ACCESS_ACCOUNTS can read this answer. Other authenticated callers receive 403 ACCESS_ACCOUNT_REQUIRED. A missing person parameter is 400 INVALID_QUERY.",
		Handler:     s.getPersonAccessAnswer,
		Resource:    "person", Kind: kindSingleton,
		Query: personAccessAnswerParams{},
		Shape: routeShape{Status: http.StatusOK, Response: model.PersonAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, accessAccountRefusal, databaseUnavailableRefusal,
			{Condition: apicode.AccessPersonMissing, Code: apicode.InvalidQuery}},
	}
})
