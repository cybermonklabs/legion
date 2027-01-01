package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Own: goingapi.OwnAccess, LeftOut: "it ends a credential grant"},

		Method: http.MethodDelete, Pattern: "/credential-grants/{id}", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "Revoke a credential grant as the caller, as the secrets broker decides: its approver, or the " +
			"person its enrollment acts for, ends it whatever project it touches, and a revoke has no way back. 204. " +
			"A grant revoked by someone it does not name is 404 CREDENTIAL_GRANT_NOT_FOUND when it belongs to a " +
			"private project the caller may not see, as is an id the broker holds no grant of, and 503 " +
			"PROJECT_ACCESS_UNAVAILABLE while the broker cannot ask Dispatch: for a grant of a secret tagged with a " +
			"project whatever the broker kept, and for any other unless it keeps an answer from within the hour that " +
			"showed the caller each project the grant's session names or whose issue its reason names; of the grants they may see, they end one " +
			"whose approver is anyone or a group that lists them, and any other is 403 NOT_APPROVER. A grant the broker saw move to another box " +
			"each time it read it, three times in a row, is 409 GRANT_MOVING, revoking nothing; the same revoke " +
			"succeeds once it stays put. A caller Dispatch calls a restricted member ends a grant only as the " +
			"person its enrollment acts for: every other grant they may see is refused them with that same 403, " +
			"with Dispatch's own message for that code. While Dispatch does not " +
			"answer the broker what kind of member the caller is (a timeout, a failed connection, a gateway's 502, " +
			"503 or 504, a 408 or a 429 whatever its body names, Dispatch's own DATABASE_UNAVAILABLE or OIDC_ISSUER_UNAVAILABLE, or a 500 naming no code " +
			"or INTERNAL, which Dispatch answers while its database fails), and the broker did not keep the caller as " +
			"a full member, only the person the grant names as its " +
			"approver ends it as an approver: every revoke through a group or as anyone then, whatever session " +
			"holds the grant, and every revoke while Dispatch answers anything else the broker cannot read (a " +
			"refused account, a kind the broker does not know, another code, a certificate or a name that does not " +
			"resolve), is 503 MEMBER_KIND_UNCHECKABLE, revoking nothing. A grant on a person's session can still " +
			"be ended then by that person, who asks Dispatch nothing; a grant on a session that acts for no person " +
			"(a service's pod, a person's pod the broker no longer maps, or a machine's own session) is ended " +
			"through the broker, until Dispatch answers, only by its named approver and, where its approver is anyone " +
			"or a group that lists them, by a person the broker kept as a full member. Needs the person and " +
			"approve scopes; a credential scoped to one project is refused. " + BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).revokeCredentialGrantV2,
		Resource: "credential-grants", Kind: routing.KindItem, Key: "{id}",
		Shape:       core.RouteShape{Status: http.StatusNoContent, Refusals: BrokerRefusalAnswers(brokerRevokeGrantCall)},
		ApproveOnly: true,
		Scope:       routing.ScopeDeployment,
		IDs:         &routing.IDRoute{Reason: "a credential grant id"},
		Refusals:    BrokerRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal}, brokerRevokeGrantCall),
		RefusalForm: routing.RefusalProblem,
	}
})
