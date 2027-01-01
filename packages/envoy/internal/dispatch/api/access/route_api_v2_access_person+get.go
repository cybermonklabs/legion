package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/access/person", Caller: core.CallerRule{Kind: core.CallerAccessAccountForAPI},
		Sight: core.SightOpenOnlyForAPI,
		Description: "Read the member kind of the person ?person= names (full, restricted, or none) and the database time " +
			"of that read (member_kind_as_of). The answer also gives whether Dispatch holds their credentials (held) and " +
			"the database time of the hold read (as_of). If the hold cannot be read, both hold fields are absent. " +
			"The answer never sets not_held_until. " +
			"Only a verified service-account token whose subject and issuer DISPATCH_ACCESS_ACCOUNTS lists can read " +
			"this answer. The handler refuses every other caller that reaches it with 403 ACCESS_ACCOUNT_REQUIRED. " +
			"A query that names no person is 400 INVALID_QUERY.",
		Handler: (&Server{Server: s}).getPersonAccessAnswer,
		Read:    core.ReadNoHistory,
		Query:   personAccessAnswerQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.PersonAnswer{},
			NoETag: "The read times (member_kind_as_of and as_of) can change without a write."},
		Resource: "person", Kind: core.KindSingletonForAPI,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, AccessAccountRefusal, accessPersonMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
