// Package grants declares the operations on a person's grants: the secrets that sessions may read, the
// machines that are logged in, and the person's own sign-ins on machines.
package grants

import (
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("grants", routing.Policy{
	Resource: "grants", Versions: routing.OnlyV2,
})

// Pages are those of the list. No grant's created_at changes, so the order is fixed.
var Pages = resource.PagedBy(keyset.Order{Name: "created", Fixed: true, Columns: []keyset.Column{
	{SQL: "created_at", Type: keyset.Time, Descending: true}, {SQL: "id", Type: keyset.Text},
}})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/me/grants",
		Description: "What the caller let others use, and may look over and end: the live grants of secrets that the caller approved or that a session of the caller's holds, " +
			"the machine logins that can still reach a secret, every service's among them, and the caller's own sign-ins on machines. " +
			"Newest first by created_at, which each kind has, and then by id. The three kinds are one list, which the page cuts, and total counts all of it. " +
			"`kind` narrows the list to one of them, and its pages and total with it. " +
			"The secrets broker says which grants these are. Where it refuses one of the kinds that the read asks for, the whole read is refused, so no list is short of a kind. " +
			"A restricted member is listed what acts for them alone. " +
			"The list is not the set of what the caller may end: DELETE /me/grants/{id} decides that by its own rule. " + brokercall.RelayText + ".",
	},
	Policy: routing.Policy{
		Kind:          routing.KindCollection,
		Key:           "{id}",
		Caller:        routing.Caller{Kind: routing.CallerPerson},
		Sight:         routing.SightOwn,
		OnRequestPool: true,
		Read:          routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:          resource.Bounds,
		Orders:        Pages.Orders(),
		Refusals:      brokercall.Refusals(slices.Concat(resource.ListRefusals, Pages.Refusals()), listCalls...),
	},
	Answers: routing.AnswerForm{Refusals: brokercall.RefusalAnswers(listCalls...)},
})

var End = routing.Declare(Operations, routing.Operation[EndInput, EndAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodDelete,
		Path:          "/me/grants/{id}",
		DefaultStatus: http.StatusNoContent,
		Description: "End a grant as the caller. There is no way back. The secrets broker says whether the caller may. " +
			"The grant of a secret is ended by its approver or by the person whose session holds it. A restricted member ends none: 403 RESTRICTED_MEMBER. " +
			"A service's login is ended by any member, and a person's machine login by that person. The sessions that it enrolled end with it. " +
			"A sign-in is ended by its person, and the access tokens made under it end too. " +
			"The id is the one that GET /me/grants gives, with its kind in front: `credential.`, `machine_login.` or `sign_in.` before the broker's own id. " +
			"An id with no such kind in front, such as one from an older list, is 400 INVALID_INPUT, and one that names no grant is 404. " +
			"Needs the scopes person and approve, and an approve-only token may. " + brokercall.RelayText + ".",
	},
	Policy: routing.Policy{
		Kind:        routing.KindItem,
		Caller:      routing.Caller{Kind: routing.CallerPersonApprove},
		Sight:       routing.SightOwn,
		Scope:       routing.ScopeDeployment,
		IDs:         &routing.IDRoute{Reason: "the id that the list of grants gives"},
		ApproveOnly: true,
		Refusals: brokercall.Refusals([]apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.RestrictedMemberEndsSecretGrant, Code: apicode.RestrictedMember},
		}, EndCredential, EndMachineLogin, EndSignIn),
	},
	Answers: routing.AnswerForm{Refusals: brokercall.RefusalAnswers(EndCredential, EndMachineLogin, EndSignIn)},
})

var listCalls = []brokercall.Call{ListCredentials, ListMachineLogins, ListSignIns}

// The calls that list and end the grants of each kind.
var (
	ListCredentials   = relayed(brokercall.Grants)
	ListMachineLogins = relayed(brokercall.MachineLogins)
	ListSignIns       = relayed(brokercall.SignIns)
	EndCredential     = ending(brokercall.RevokeGrant)
	EndMachineLogin   = ending(brokercall.RevokeMachineLogin)
	EndSignIn         = ending(brokercall.RevokeSignIn)
)

// ending has one refusal for a grant that the broker doesn't have, whatever kind its id names.
func ending(call brokercall.Call) brokercall.Call {
	call.Missing = brokercall.RevokeGrant.Missing
	return relayed(call)
}

// relayed is call without the refusals of what Dispatch alone puts into it: the person, the body, and the
// id, which goes to the broker only as a UUID. No next request of the caller's can answer one of them.
func relayed(call brokercall.Call) brokercall.Call {
	for _, own := range []apicode.Code{
		apicode.ApproverIsGroup, apicode.ApproverRequired, apicode.PersonRequired, apicode.InvalidRevoke, apicode.RequestTooLarge,
		apicode.GrantIDInput, apicode.CredentialIDInput, apicode.SigninIDInput,
	} {
		call = call.Without(own)
	}
	return call
}

type ListInput struct {
	routing.Chain
	resource.TokenPage
	Kind string `query:"kind" enum:"credential,machine_login,sign_in" doc:"Lists the grants of this kind alone. The broker is then asked for no other kind, so its refusal of one refuses nothing here."`
}

type ListAnswer struct{ Body dispatchwire.List[Grant] }

type EndInput struct {
	routing.Chain
	ID string `path:"id"`
}

type EndAnswer struct{}

// The kinds of a grant. Each is also the name of the member that holds what only this kind has.
const (
	KindCredential   = "credential"
	KindMachineLogin = "machine_login"
	KindSignIn       = "sign_in"
)

type Grant struct {
	ID           string        `json:"id" doc:"What DELETE /me/grants/{id} takes. Give it back as it came."`
	Kind         string        `json:"kind" enum:"credential,machine_login,sign_in" doc:"Which of the members credential, machine_login and sign_in holds the rest. The other two are null."`
	CreatedAt    time.Time     `json:"created_at" doc:"When the secret was granted, the login approved or first made, or the person first signed in there."`
	Credential   *SecretGrant  `json:"credential" ornull:"true"`
	MachineLogin *MachineLogin `json:"machine_login" ornull:"true"`
	SignIn       *SignIn       `json:"sign_in" ornull:"true"`
}

type SecretGrant struct {
	Names     []string     `json:"names" nullable:"false" doc:"The secrets that it covers."`
	Granted   string       `json:"granted" enum:"automatic,approval" doc:"automatic where the policy gave it without asking."`
	RecordID  *string      `json:"record_id" doc:"The credential request that the approval rests on. Null for an automatic grant."`
	Approver  *string      `json:"approver" doc:"The approver on record: a person's login, a group as group:<address>, or anyone. Null for an automatic grant."`
	DecidedBy *string      `json:"decided_by" doc:"The login of the person who approved it, or judge:<model> where the model judge did. Null for an automatic grant."`
	ExpiresAt *time.Time   `json:"expires_at" doc:"Null for a grant that lasts until its session ends."`
	Session   GrantSession `json:"session" doc:"The session that holds it."`
}

type GrantSession struct {
	Kind      string  `json:"kind" doc:"session on a machine that its person logged in, or pod."`
	RuntimeID string  `json:"runtime_id" doc:"What names the session on its machine, or the pod's UID."`
	Operator  string  `json:"operator" doc:"The person whom the session acts for now. Empty where it acts for none."`
	Slot      *string `json:"slot" doc:"The pod slot that it holds, or null."`
}

type MachineLogin struct {
	CredentialID   string    `json:"credential_id" doc:"The broker's own id of the login, which a decision of its request answers too."`
	Host           string    `json:"host" doc:"The machine's host name, or the account or instance that a token login proved."`
	Service        *string   `json:"service" doc:"The service that the login is for. Null for a person's own machine."`
	Subject        *string   `json:"subject" doc:"What a token login proved. Null for a login that a person approved."`
	Person         *string   `json:"person" doc:"The person whom a pod's login acts for. Null for every other login."`
	ApprovedBy     string    `json:"approved_by" doc:"The login of the person who approved it. Empty for a token login, which nobody approves."`
	ExpiresAt      time.Time `json:"expires_at"`
	Expired        bool      `json:"expired" doc:"True where the login enrolls nothing more and a session that it enrolled still runs."`
	DispatchScopes *[]string `json:"dispatch_scopes" doc:"The scopes that a sign-in to Dispatch alone was approved with. Null for every other login."`
	Reason         string    `json:"reason" doc:"The reason that the login's request gave, or empty."`
}

type SignIn struct {
	Machine    string    `json:"machine" doc:"The account of the machine that the person signed in on."`
	Thumbprint string    `json:"thumbprint" doc:"The thumbprint of the machine's key, which tells this sign-in from the person's others."`
	LastUsedAt time.Time `json:"last_used_at"`
	Approve    bool      `json:"approve" doc:"Whether the person confirmed the scope approve for it."`
}
