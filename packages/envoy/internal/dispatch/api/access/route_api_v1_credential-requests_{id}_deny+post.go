package access

import (
	"net/http"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/credential-requests/{id}/deny",
	Caller:      core.CallerRule{Kind: core.CallerPersonApproveForAPI},
	Sight:       core.SightOpenOnlyForAPI,
	OwnerRules:  []store.OwnerRule{store.OwnerRechecksPresentingPersonalToken},
	Description: "Deny a machine login as the caller with its typed code; the broker decides whether the caller is its approver, and refuses a secret request with 403 DECIDE_ON_BROKER_PAGE naming its page on the secrets broker. A secret request of a private project the caller may not see is 404, as an id no request has, and 503 PROJECT_ACCESS_UNAVAILABLE while the broker cannot ask Dispatch. A service's machine login is denied by anyone signed in but a caller Dispatch calls a restricted member: 403 NOT_APPROVER, and 503 MEMBER_KIND_UNCHECKABLE while the broker cannot ask Dispatch what kind of member the caller is, denying nothing.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).denyCredentialRecord(arg0, arg1)
	},
	GoingExempt:       core.GoingWriteNoToolYet,
	Successor:         core.SuccessorIs(http.MethodPut, "/credential-requests/{id}/state"),
	WriteClass:        routing.ScopeDeployment,
	ID:                &routing.IDRoute{Reason: "a credential request id"},
	ApproveOnly:       true,
	CreatesCredential: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: cipherwire.StateResponse{}, Request: credentialDecisionInput{}, OptionalRequest: true,
	},
})
