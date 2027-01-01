package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/access/person", Caller: routing.Caller{Kind: routing.CallerAccessAccount},
		Sight: routing.SightOpenOnly,
		Description: "Read the member kind of the person ?person= names (full, restricted, or none for a person Dispatch " +
			"holds no row of), the database time the answer rests on, and held, false, since this Dispatch holds no " +
			"person's credentials: the answer the secrets broker reads. Only a verified service-account token whose " +
			"subject and issuer an entry of DISPATCH_ACCESS_ACCOUNTS names reads it. When any service-account " +
			"list is set, a service token not listed for this route is 401 UNAUTHORIZED. Other callers receive " +
			"403 ACCESS_ACCOUNT_REQUIRED. A query that names no person is 400 INVALID_QUERY.",
		Handler: (&Server{Server: s}).getPersonAccessAnswer,
		Read:    core.ReadNoHistory,
		Query:   personAccessAnswerQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.PersonAnswer{},
			NoETag: "Its as_of is the database's now() of the read's own statement (access.PersonAnswer)."},
		Resource: "person", Kind: routing.KindSingleton,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, AccessAccountRefusal, accessPersonMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
