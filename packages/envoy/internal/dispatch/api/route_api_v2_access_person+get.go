package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/access/person", Auth: authBearer,
		Sight: sightOpenOnly,
		Description: "Read the member kind of the person ?person= names (full, restricted, or none), whether Dispatch " +
			"holds their credentials (held), and the database time of the standing read (as_of). If standing cannot " +
			"be read, the answer keeps member_kind and omits held and as_of. It never sets not_held_until. " +
			"Only a verified service-account token whose subject and issuer DISPATCH_ACCESS_ACCOUNTS lists can read " +
			"this answer. The handler refuses every other caller that reaches it with 403 ACCESS_ACCOUNT_REQUIRED. " +
			"A query that names no person is 400 INVALID_QUERY.",
		Handler: s.getPersonAccessAnswer,
		Read:    readNoHistory,
		Query:   personAccessAnswerQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: model.PersonAnswer{},
			NoETag: "The time of the standing read (as_of) can change without a write."},
		Resource: "person", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, accessAccountRefusal, accessPersonMissingRefusal},
	}
})
