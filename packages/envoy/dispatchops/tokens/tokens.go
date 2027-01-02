// Package tokens declares the operations on Dispatch's personal tokens. A personal token is a
// credential of one person, for an agent or a program that acts as that person.
package tokens

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("tokens", routing.Policy{
	Resource: "tokens", Key: "{id}", Versions: routing.OnlyV2,
})

// Pages orders the list: newest first, and by id where two tokens are of one moment.
var Pages = resource.PagedBy(keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "created_at", Type: keyset.Time, Descending: true},
	{SQL: "id::uuid", Type: keyset.UUID, Descending: true},
}})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/tokens",
		Description: "The caller's own personal tokens, newest first. A revoked token stays in the list, with its revoked_at. " +
			"A request made with a token leaves out each other token that lists a project which the request may not see.",
	},
	Policy: routing.Policy{
		Kind:       routing.KindCollection,
		Caller:     routing.Caller{Kind: routing.CallerPerson},
		Sight:      routing.SightOwn,
		OwnerRules: []ownerrule.Rule{ownerrule.ManagesPersonalTokens},
		Read:       routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:       resource.Bounds,
		Orders:     Pages.Orders(),
		Refusals:   Pages.Refusals(),
	},
})

var Create = routing.Declare(Operations, routing.Operation[CreateInput, CreateAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/tokens",
		DefaultStatus: http.StatusCreated,
		Description: "Make a personal token for the caller's person. This answer alone shows its secret, so no Idempotency-Key keeps it: " +
			"a repeat under the key is 409 KEY_COMMITTED and makes no second token.",
	},
	Policy: routing.Policy{
		Kind:              routing.KindCollection,
		Caller:            routing.Caller{Kind: routing.CallerPersonApprove},
		Sight:             routing.SightOwn,
		Scope:             routing.ScopeSession,
		OwnerRules:        []ownerrule.Rule{ownerrule.ManagesPersonalTokens},
		CreatesCredential: true,
		AnswerHoldsSecret: true,
		Refusals: []apicode.Refusal{
			valueInvalid, scopesInvalid, scopeNotHeld, projectsMissing,
			{Condition: apicode.AgentTokenNameBlank, Code: apicode.AgentTokenInput},
			{Condition: apicode.AgentTokenExpiryOutOfBounds, Code: apicode.AgentTokenInput},
			{Condition: apicode.TokenProjectsInvalid, Code: apicode.TokenProjectsInput},
		},
	},
})

var Change = routing.Declare(Operations, routing.Operation[ChangeInput, Answer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/tokens/{id}",
		Description: "Give one of the caller's own tokens another set of scopes. The token keeps its expires_at. " +
			"An id that is no token is 404 AGENT_TOKEN_NOT_FOUND, and so is another person's token, and one that lists a project which the caller's credential does not see.",
	},
	Policy: routing.Policy{
		Kind:              routing.KindItem,
		Caller:            routing.Caller{Kind: routing.CallerPersonApprove},
		Sight:             routing.SightOwn,
		Scope:             routing.ScopeSession,
		IDs:               &routing.IDRoute{Reason: "a personal token id"},
		OwnerRules:        []ownerrule.Rule{ownerrule.ManagesPersonalTokens},
		CreatesCredential: true,
		Refusals: []apicode.Refusal{
			valueInvalid, scopesInvalid, scopeNotHeld, projectsMissing,
			{Condition: apicode.AgentTokenMissing, Code: apicode.AgentTokenNotFound},
		},
	},
})

var Revoke = routing.Declare(Operations, routing.Operation[RevokeInput, RevokeAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodDelete,
		Path:          "/tokens/{id}",
		DefaultStatus: http.StatusNoContent,
		Description: "Revoke a personal agent token. The caller's own needs the person and approve scopes. Anybody's needs an " +
			"administrator (DISPATCH_ADMINS) as well, at a browser or with a credential that lists no project and is no " +
			"approve-only token. It fails authentication with 401 TOKEN_REVOKED from then on, and stays in its owner's list " +
			"with its revoked_at and, as its revoked_by, the person who revoked it. 204, a token revoked already included, " +
			"which keeps its first revoke. 404 AGENT_TOKEN_NOT_FOUND, in the same words, for an id that is no token and for " +
			"one that this caller may not revoke, such as an own token that GET leaves out of this request's list.",
	},
	Policy: routing.Policy{
		Kind:        routing.KindItem,
		Caller:      routing.Caller{Kind: routing.CallerPersonApprove},
		Sight:       routing.SightOwn,
		Scope:       routing.ScopeSession,
		ApproveOnly: true,
		IDs:         &routing.IDRoute{Reason: "a personal token id"},
		OwnerRules:  []ownerrule.Rule{ownerrule.ManagesPersonalTokens, ownerrule.RevokesAnyPersonalToken},
		Refusals:    []apicode.Refusal{valueInvalid, {Condition: apicode.AgentTokenMissing, Code: apicode.AgentTokenNotFound}},
	},
})

var (
	valueInvalid    = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	scopesInvalid   = apicode.Refusal{Condition: apicode.TokenScopesInvalid, Code: apicode.TokenScopesInput}
	scopeNotHeld    = apicode.Refusal{Condition: apicode.TokenScopeNotHeld, Code: apicode.OAuthScopeRequired}
	projectsMissing = apicode.Refusal{Condition: apicode.TokenProjectsMissing, Code: apicode.ProjectsRequired}
)

type ListInput struct {
	routing.Chain
	resource.TokenPage
}

type ListAnswer struct{ Body dispatchwire.List[Token] }

type CreateInput struct {
	routing.Chain
	Body NewToken
}

type ChangeInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body TokenChange
}

type RevokeInput struct {
	routing.Chain
	ID string `path:"id"`
}

type RevokeAnswer struct{}

type CreateAnswer struct{ Body CreatedToken }

type Answer struct{ Body Token }

type NewToken struct {
	Name      string     `json:"name" required:"true" minLength:"1" doc:"More than space alone. The space around it is not kept."`
	Scopes    *[]string  `json:"scopes" enum:"person,approve,p0,settings,issue-create,read" doc:"What the token may do: of these, each that the caller's own credential holds, and read, which every caller may give. Without it, the token gets person and approve, as far as the caller holds them. approve needs person beside it. read makes a token that only reads, and stands alone or beside person."`
	Projects  []string   `json:"projects" doc:"The projects that the token is held to, each one that the caller sees, and at most 16 different ones. A restricted member names one or more, and so does a caller whose own token lists projects, for a token that writes. A token that only reads lists none."`
	ExpiresAt *time.Time `json:"expires_at" doc:"When the token stops working: after now, and at most 366 days after it. Without it, 90 days after now."`
}

type TokenChange struct {
	Scopes *[]string `json:"scopes" required:"true" nullable:"false" enum:"person,approve,p0,settings,issue-create" doc:"The whole set that the token is to hold, of scopes that the caller's own credential holds. approve needs person beside it. A token that only reads keeps the scopes that it has, and no other token becomes one. A caller whose own token lists projects gives a token that lists none no scope that it does not hold already."`
}

type Token struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix" doc:"The eight characters of the secret after dsp_, by which its owner tells it from the others."`
	Scopes     []string   `json:"scopes"`
	Projects   []string   `json:"projects" doc:"The projects that the token is held to. Empty where it lists none."`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	RevokedBy  *string    `json:"revoked_by" doc:"Who revoked the token: its owner, or an administrator."`
	ExpiresAt  time.Time  `json:"expires_at"`
}

// CreatedToken is a type of its own, so that no other answer can hold a secret.
type CreatedToken struct {
	Token
	Secret string `json:"token" doc:"The secret. No other answer shows it."`
}
