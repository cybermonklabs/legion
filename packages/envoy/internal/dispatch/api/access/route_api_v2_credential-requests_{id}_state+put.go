package access

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/credential-requests/{id}/state", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOpenOnlyForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerRechecksPresentingPersonalToken},
		Description: "Decide a machine login as the caller, or dismiss an expired credential " +
			"request. state approved or denied decides a machine login, and code is the login's " +
			"confirmation code as the person typed it, which the secrets broker checks on both. scopes goes with " +
			"state approved alone: the scopes a Dispatch sign-in's approval grants, [] for none. The broker " +
			"refuses a sign-in's approval that names no scopes, and a box-approve request's that does not name " +
			"approve alone, 400 SCOPES_REQUIRED, one with a scope the sign-in " +
			"did not ask for, and any with a machine login, 400 SCOPE_NOT_ASKED, and one with a scope no sign-in " +
			"may hold 400 SCOPE_NOT_CONSENTABLE; Dispatch refuses scopes with state denied or dismissed 400 " +
			"INVALID_BODY and asks the broker nothing. The broker " +
			"decides whether the caller is its approver, refuses a secret request with 403 JUDGE_DECIDES while the " +
			"model judge holds it and otherwise with 403 DECIDE_ON_BROKER_PAGE, naming its page on the broker in " +
			"approve_url where the broker serves one, and refuses a code that is missing or not the login's " +
			"own. A service's machine login is denied by anyone signed in but a caller Dispatch calls a restricted " +
			"member. A request " +
			"the broker already holds in that state, sent by a caller the broker's rule of who decides it admits, is " +
			"answered as it stands, relaying nothing: an approval of an approved service's machine login sent by " +
			"anyone signed in (the broker approves no service's login now), and a decision of another sent by the " +
			"person its approver names. An approval that names scopes is always relayed, since the request does " +
			"not say which scopes were approved. A deny of a service's machine login " +
			"is relayed, since the broker asks what kind of member its caller is, and where the code read the " +
			"login already denied, the broker's refusal of a decided login (below) is answered 200 that login as it " +
			"stands. Answers 200 the request as the broker " +
			"records it once decided, the record POST /api/v2/machine-login-lookups answers. state dismissed takes " +
			"an expired request, a secret request or a machine login whose deadline passed before anybody decided " +
			"it, off the lists for good, the caller's and, for a shared request, everybody's, and answers 200 the " +
			"dismissal: only a person whose list holds it may dismiss it, " +
			"and a caller Dispatch calls a restricted member dismisses only their own machine logins; a request " +
			"already dismissed is answered the dismissal the broker holds, and nothing is written. A caller the " +
			"broker does not let decide or dismiss a request is 403 NOT_APPROVER, with Dispatch's own message for that code; a request that can " +
			"still be decided is 409 RECORD_PENDING to a dismissal, and one that was decided, or cancelled before " +
			"its deadline, is 409 RECORD_TERMINAL to a decision and a dismissal alike; and while the broker cannot " +
			"ask Dispatch what kind of member the caller is, and did not keep the caller as a full member within the " +
			"hour, a deny of a service's machine login, and a dismissal " +
			"of a secret request or of a service's machine login, is 503 MEMBER_KIND_UNCHECKABLE, writing nothing. " +
			"A decision of a machine login is 503 DATABASE_UNAVAILABLE, deciding nothing, while the broker " +
			"cannot read the keys it signs its tokens with. " +
			"A secret request " +
			"of a private project the caller may not see is 404 CREDENTIAL_REQUEST_NOT_FOUND, as is an id the broker " +
			"holds no request of, and 503 PROJECT_ACCESS_UNAVAILABLE while the broker cannot ask Dispatch: for a " +
			"request for a secret tagged with a project whatever the broker kept, and for any other unless it keeps " +
			"an answer from within the hour that showed the caller each project the request's session names or whose " +
			"issue its reason names. Deciding " +
			"needs the person and approve scopes, dismissing the person scope; a credential scoped to one project is " +
			"refused. An approve-only token (the secrets broker's proxy for a person's approvals) may decide, and " +
			"may dismiss nothing: state dismissed is 403 APPROVE_ONLY_TOKEN. " + core.BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).putCredentialRequestStateV2,
		Resource: "state", Kind: core.KindStateForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyStateUnionForAPI, Arms: map[string]reflect.Type{
			"approved": reflect.TypeFor[credentialRequestApproveV2Input](), "denied": reflect.TypeFor[credentialRequestDenyV2Input](),
			"dismissed": reflect.TypeFor[credentialRequestDismissV2Input](),
		}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: cipherwire.RecordResponse{},
			Also:     []core.RouteAnswer{{Status: http.StatusOK, Body: cipherwire.DismissResponse{}}},
			Refusals: core.BrokerRefusalAnswers(brokerDecisionCall, brokerDismissalCall, core.BrokerLookupCall.Without(apicode.NoSuchCode)),
		},
		Authorities: []core.AuthorityRuleForAPI{
			{Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "state"}, Value: "approved", Scopes: core.V2SettlesScope},
			{Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "state"}, Value: "denied", Scopes: core.V2SettlesScope},
			{Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "state"}, Value: "dismissed", Scopes: core.V2PersonScope},
		},
		CreatesCredentialStates: []string{"approved", "denied"},
		ApproveOnly:             true,
		ApproveStates:           []string{"approved", "denied"},
		Scope:                   core.ScopeDeploymentForAPI,
		IDs:                     &core.IdRoute{Reason: "a credential request id"},
		Refusals:                core.BrokerRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal, scopesWithoutApprovalRefusal}, brokerDecisionCall, brokerDismissalCall, core.BrokerLookupCall.Without(apicode.NoSuchCode)),
		RefusalForm:             core.RefusalProblem,
	}
})
