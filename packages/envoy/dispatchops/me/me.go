// Package me declares the operations on the caller's own entry: who Dispatch takes them for.
package me

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("me", routing.Policy{Resource: "me", Versions: routing.OnlyV2})

var Read = routing.Declare(Operations, routing.Operation[ReadInput, ReadAnswer]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/me", Description: readDescription},
	Policy: routing.Policy{
		Kind:          routing.KindSingleton,
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightOwn,
		OnRequestPool: true,
		DeploysScope:  true,
		Read:          routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfCaller},
		Refusals:      []apicode.Refusal{{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}},
	},
})

const readDescription = "Who the server takes the caller for. " +
	"kind is user for a person at a browser and agent for every " +
	"other credential, a personal token holding the person scope included, since the kind names the " +
	"credential and not the act. person is the lowercase email of the person the credential acts for: the " +
	"person at the browser, a personal token's owner, or a broker-issued token's person, null for the shared " +
	"token, a service-account token and a broker-issued token that names a service. session is the session the credential proved, " +
	"null for every credential but an access token the secrets broker issued; service is a verified " +
	"service-account token's Kubernetes subject, or the service a broker-issued token naming no person " +
	"names: the fleet of a machine nobody has signed in on, a read entry's service, the Kubernetes account " +
	"an exchange entry lists, or a job's identity as its job entry lists it, null for every other; project " +
	"is the project key the credential's token names, null where it names none, a job's token " +
	"whose entry names public among them; a token that names a project writes other projects' objects as a " +
	"credential that names none does, a private project it does not name excepted. project_scope is the project scope of an access token the secrets " +
	"broker issued, null for every other credential: named for a token an operator's or a job's entry mapped " +
	"to its project, for a restricted member's machine login, which names its person and its one project, " +
	"and for an exchange entry's token naming its account and no project, public for a job's " +
	"token that names no one project, person for a person's own token and for a machine's token that names " +
	"no person, and none for a read entry's token; a token narrowed to reading answers the word it narrows. " +
	"project_lost is true for a token that was held to one project and lost it, and left out for every other credential. " +
	"scopes is the " +
	"OAuth scopes the credential holds, [] for none: person acts as the person on the routes the dashboard " +
	"reaches, approve settles what a person settles, and p0 makes work P0: it sets an issue's own priority 0, " +
	"and it lets a move under a parent, a clear of an issue's own priority and a new issue with no priority " +
	"make an issue P0 by the priority it takes from an issue above it, though the parent's architect files " +
	"such a new issue without it (a person at a browser holds all, a personal token holds p0 only where " +
	"its maker gave it, a Dispatch sign-in's broker-issued token holds it only where its person ticked it, and " +
	"no other broker-issued token, shared token or service-account token holds it). Read-only credentials " +
	"list read after those scopes. " +
	"cut is their past read time in UTC, or null when there is no cut; this route reports the cut rather than " +
	"reading Dispatch at that time. A Legion daemon's own broker token answers [\"legion-status\"], the " +
	"scope that proves it for its step records, its plans and its role-holder publications. The broker " +
	"token of the pod the broker's BROKER_EXCHANGE_ISSUE_CREATE_PODS names for its account, such as a project's " +
	"controller pod, answers [\"issue-create\"] when the trade proves its registered key and does not ask for read. " +
	"With DISPATCH_ISSUE_CREATE_SCOPE on, that scope lets it create issues only in the one project it names. " +
	"A deploy token answers [\"deploys\"]. sign_in_required " +
	"is true where Dispatch refuses " +
	"every write of the credential with a 403 until a person signs in on its machine, which " +
	"is a broker-issued token of a machine nobody has signed in on, and false for every other credential, " +
	"including a job's token, an exchange entry's token naming its account and every read-only credential. " +
	"admin is true only when the caller's own browser sign-in is authorized to manage members. " +
	"origins is the origins this Dispatch answers at and reads dashboard links of, the canonical one first, " +
	"absent where the server is configured with no other. " +
	"github_account is the GitHub account linked to the verified sign-in of the caller's browser. left_out names it where the " +
	"request has no such sign-in: every token, and a browser whose sign-in names no verified account."

var Change = routing.Declare(Operations, routing.Operation[ChangeInput, ReadAnswer]{
	Huma: huma.Operation{Method: http.MethodPatch, Path: "/me", Description: changeDescription},
	Policy: routing.Policy{
		Kind:        routing.KindSingleton,
		Caller:      routing.Caller{Kind: routing.CallerBrowser},
		Sight:       routing.SightOwn,
		Scope:       routing.ScopeSession,
		OwnerRules:  []ownerrule.Rule{ownerrule.EndsReaderProofs},
		GoingExempt: "only the signed-in person ends their own GitHub account link",
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.BrowserPrincipalMissing, Code: apicode.BrowserSignInRequired},
		},
	},
})

const changeDescription = "Change what Dispatch holds of the caller. A body that names no member of these is 400 INVALID_INPUT. " +
	"`github_account: null` ends the link of the GitHub account of the browser's verified sign-in: its sealed tokens and " +
	"the proofs that it gave are deleted, and connection_generation goes up by one. An account that is not linked stays as it is, and so does the " +
	"link of every other sign-in. Any other value is 400 INVALID_INPUT, since an account is linked by GitHub's own sign-in. " +
	"Needs a request from the same origin. A token, and a browser whose sign-in names no verified account, are " +
	"403 BROWSER_SIGN_IN_REQUIRED. Answers as GET /me does."

type ReadInput struct{ routing.Chain }

type ReadAnswer struct{ Body MeV2 }

type ChangeInput struct {
	routing.Chain
	Body MeChange
}

type MeChange struct {
	_ struct{} `json:"-" additionalProperties:"false"`

	GitHubAccount *NoGitHubAccount `json:"github_account" ornull:"true" doc:"null ends the link. No other value is taken."`
}

// NoGitHubAccount has no member, because a request can give the account no value but null.
type NoGitHubAccount struct{}

type MeV2 struct {
	Kind           string   `json:"kind" enum:"user,agent"`
	Person         *string  `json:"person"`
	Session        *string  `json:"session"`
	Service        *string  `json:"service"`
	Project        *string  `json:"project"`
	ProjectScope   *string  `json:"project_scope"`
	ProjectLost    bool     `json:"project_lost,omitempty" doc:"True for a token that was held to one project and lost it. Dispatch refuses it everything in a private project and, unlike a token that was never held to one, every write that belongs to the whole deployment. The lost project is not named. Absent for every other credential, and from a Dispatch older than the field."`
	Scopes         []string `json:"scopes"`
	Cut            *string  `json:"cut"`
	MemberKind     *string  `json:"member_kind" enum:"full,restricted"`
	SignInRequired bool     `json:"sign_in_required"`
	Admin          bool     `json:"admin"`
	Origins        []string `json:"origins,omitempty" doc:"The origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS). Absent where the server is configured with neither list. A link at any of these origins names the item its path names."`

	GitHubAccount *GitHubAccountStatus `json:"github_account,omitempty" doc:"The GitHub account linked to the browser's verified sign-in. Absent where left_out names it."`
	LeftOut       []string             `json:"left_out" nullable:"false" enum:"github_account" doc:"The parts that this request's credential may not read, which the answer does not hold."`
}

// The states of a linked GitHub account are dispatchgithub's.
type GitHubAccountStatus struct {
	State                string  `json:"state" enum:"connected,reconnect_required,unlinked"`
	GitHubUserID         *string `json:"github_user_id"`
	GitHubLogin          *string `json:"github_login"`
	ConnectionGeneration string  `json:"connection_generation"`
}
