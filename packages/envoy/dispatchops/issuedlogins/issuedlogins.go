// Package issuedlogins declares the call by which the secrets broker has Dispatch record a login before
// it hands the login out. Package access of internal/dispatch/api holds the handler
// (IssuedLoginOperations).
package issuedlogins

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("issuedlogins", routing.Policy{Versions: routing.OnlyInternal, Resource: "logins"})

// Record is the broker's call.
var Record = routing.Declare(Operations, routing.Operation[RecordInput, struct{}]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/access/logins",
		DefaultStatus: http.StatusNoContent,
		Description: "Record which projects the session holds a login for, before the secrets broker hands that login out. " +
			"From then on a person who may not see one of the projects does not find the agent. " +
			"It stores what the session's first request under the login would store, the agent's person too, so a repeat stores nothing new. A session that another person has stays theirs until that request. " +
			"projects is the login's whole list, and project_scope is the word of the broker's introspection answer. " +
			"Nobody is refused the login for a record that is missing: 503 TRANSACTION_TIMEOUT says that it was not all stored and that the broker can send it again. " +
			"A body that names no session or no project, or a session id that is too long, is 400 INVALID_BODY. " +
			"Only a verified service-account token whose subject and issuer an entry of DISPATCH_ACCESS_ACCOUNTS names records one. " +
			"When any service-account list is set, a service token not listed for this route is 401 UNAUTHORIZED. " +
			"Other callers receive 403 ACCESS_ACCOUNT_REQUIRED.",
	},
	Policy: routing.Policy{
		Caller:       routing.Caller{Kind: routing.CallerAccessAccount},
		Programs:     []routing.Program{routing.SecretsBroker},
		Sight:        routing.SightOpenOnly,
		Scope:        routing.ScopeSession,
		Kind:         routing.KindCollection,
		NoRequestKey: true,
		NoSession:    true,
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.AccessAccountMissing, Code: apicode.AccessAccountRequired},
			{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout},
			{Condition: apicode.IssuedLoginInvalid, Code: apicode.InvalidBody},
		},
	},
})

type RecordInput struct {
	routing.Chain
	Body cipheroauth.IssuedLogin
}
