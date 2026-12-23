package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/access/person", Caller: callerRule{Kind: callerAccessAccount},
		Sight: sightOpenOnly,
		Description: "Read the member kind of the person ?person= names (full, restricted, or none for a person Dispatch " +
			"holds no row of), the database time the answer rests on, and held, false, since this Dispatch holds no " +
			"person's credentials: the answer the secrets broker reads. Only a verified service-account token whose " +
			"subject and issuer an entry of DISPATCH_ACCESS_ACCOUNTS names reads it; any other service-account token is " +
			"401 UNAUTHORIZED, a bearer Dispatch does not know, while that setting or DISPATCH_PROJECT_REPOSITORY_READERS " +
			"names any entry, and every other caller is 403 ACCESS_ACCOUNT_REQUIRED. A query that names no person is 400 " +
			"INVALID_QUERY.",
		Handler: s.getPersonAccessAnswer,
		Read:    readNoHistory,
		Query:   personAccessAnswerQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: model.PersonAnswer{},
			NoETag: "Its as_of is the database's now() of the read's own statement (access.PersonAnswer)."},
		Resource: "person", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, accessAccountRefusal, accessPersonMissingRefusal},
	}
})
