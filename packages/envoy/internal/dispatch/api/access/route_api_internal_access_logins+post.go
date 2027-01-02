package access

import (
	"net/http"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/access/logins", Caller: routing.Caller{Kind: routing.CallerAccessAccount}, Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.SecretsBroker}},
		Sight:    routing.SightOpenOnly,
		Description: "Record which projects the session holds a login for, before the secrets broker hands that login out. " +
			"From then on a person who may not see one of the projects does not find the agent. " +
			"It stores what the session's first request under the login would store, the agent's person too, so a repeat stores nothing new. A session that another person has stays theirs until that request. " +
			"projects is the login's whole list, and project_scope is the word of the broker's introspection answer. " +
			"Nobody is refused the login for a record that is missing: 503 TRANSACTION_TIMEOUT says that it was not all stored and that the broker can send it again. " +
			"A body that names no session or no project, or a session id that is too long, is 400 INVALID_BODY. " +
			"Only a verified service-account token whose subject and issuer an entry of DISPATCH_ACCESS_ACCOUNTS names records one. " +
			"When any service-account list is set, a service token not listed for this route is 401 UNAUTHORIZED. " +
			"Other callers receive 403 ACCESS_ACCOUNT_REQUIRED.",
		Handler: (&Server{Server: s}).postIssuedLogin, Resource: "logins", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: cipheroauth.IssuedLogin{}},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: routing.ScopeSession, NoRequestKey: true, NoSession: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, AccessAccountRefusal,
			{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout},
			{Condition: apicode.IssuedLoginInvalid, Code: apicode.InvalidBody},
		},
	}
})
