package credentialrequests

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// The states that a person gives a credential request.
const (
	Approved  = "approved"
	Denied    = "denied"
	Dismissed = "dismissed"
)

var Decide = routing.Declare(Operations, routing.Operation[DecideInput, DecideAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/me/credential-requests/{id}",
		Description: "Decide a machine login or a sign-in as the caller, or dismiss a request that expired before anybody decided it. " +
			"The secrets broker says whether the caller may, and the approver that it gets is always the caller's person. " +
			"An approval and a denial need the scopes person and approve, and a dismissal needs person alone. " +
			"An approve-only token may approve and deny, and may not dismiss. " +
			"A secret request is decided on the broker's own page: 403 DECIDE_ON_BROKER_PAGE names it in approve_url. " +
			"A request that the broker holds in that state already is answered as it stands. " + brokercall.RelayText + ".",
	},
	Policy: routing.Policy{
		Kind:   routing.KindItem,
		Caller: routing.Caller{Kind: routing.CallerPerson},
		Sight:  routing.SightOpenOnly,
		Scope:  routing.ScopeDeployment,
		IDs:    &routing.IDRoute{Reason: "a credential request id"},
		Authorities: append(routing.AnyoneChanges("code", "scopes"),
			settles(Approved), settles(Denied),
			routing.AuthorityRule{Where: state, Value: Dismissed, Scopes: routing.Scopes{cipheroauth.ScopePerson}},
		),
		CreatesCredentialStates: []string{Approved, Denied},
		ApproveOnly:             true,
		ApproveStates:           []string{Approved, Denied},
		KeptAnswer:              routing.KeptNoProject,
		Refusals: brokercall.Refusals([]apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
		}, brokerCalls...),
	},
	Answers: routing.AnswerForm{Refusals: brokercall.RefusalAnswers(brokerCalls...)},
})

var brokerCalls = []brokercall.Call{
	Relayed(brokercall.Decision), Relayed(brokercall.Dismissal), Relayed(brokercall.MachineLookup.Without(apicode.NoSuchCode)),
}

// Relayed is call without the refusals of what Dispatch alone puts into it: the approver, the form of
// the body, and the scopes of a denial, which Dispatch refuses first. No next request of the caller's
// can answer one of them.
func Relayed(call brokercall.Call) brokercall.Call {
	for _, own := range []apicode.Code{
		apicode.ApproverAccountInput, apicode.ApproverIsGroup, apicode.ApproverRequired,
		apicode.InvalidDecision, apicode.InvalidDismissal, apicode.InvalidLookup, apicode.ScopesOnDenial,
	} {
		call = call.Without(own)
	}
	return call
}

var state = routing.AuthorityWhere{In: routing.PartBody, Name: "state"}

func settles(decision string) routing.AuthorityRule {
	return routing.AuthorityRule{Where: state, Value: decision, Scopes: routing.Scopes{cipheroauth.ScopePerson, cipheroauth.ScopeApprove}}
}

type DecideInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body CredentialRequestDecision
}

type DecideAnswer struct{ Body Decided }

// CredentialRequestDecision refuses a member that it does not declare. A machine login takes no scopes, so
// an approval whose `scopes` is misspelt would otherwise approve the whole login for a person who meant to
// limit it.
type CredentialRequestDecision struct {
	_ struct{} `json:"-" additionalProperties:"false"`

	State  string    `json:"state" required:"true" enum:"approved,denied,dismissed"`
	Code   *string   `json:"code" doc:"The confirmation code as the person typed it, for an approval and a denial. The broker checks it on both."`
	Scopes *[]string `json:"scopes" doc:"The scopes that the approval of a Dispatch sign-in grants, of those it asked for; [] grants none. The approval of a box sign-in names approve alone. A machine login takes none, and no state but approved takes any."`
}

type Decided struct {
	RecordID     string     `json:"record_id"`
	State        string     `json:"state" enum:"pending,expired,approved,denied,dismissed"`
	DecidedAt    *time.Time `json:"decided_at" doc:"When the request was decided or dismissed, by the broker's clock. Null after an approval or a denial that this call made, since the broker then gives no time."`
	CredentialID *string    `json:"credential_id" doc:"Null unless an approval made a credential."`
}
