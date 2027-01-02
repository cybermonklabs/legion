// Package settings declares the operations on how a Dispatch is set up. The settings are one resource of
// the whole deployment, in parts, and no project's.
package settings

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("settings", routing.Policy{
	Resource: "settings", Kind: routing.KindSingleton, Versions: routing.OnlyV2,
})

var Read = routing.Declare(Operations, routing.Operation[ReadInput, Answer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/settings",
		Description: "How this Dispatch is set up. Every signed-in caller reads it, a limited member too, and left_out names each part " +
			"that the caller's credential may not read. new_issue and text_model are in every answer. credential_broker is left out " +
			"for a credential without the person scope, and push for every caller that is not a person's browser.",
	},
	Policy: routing.Policy{
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightFiltered,
		OwnerRules:    []ownerrule.Rule{ownerrule.ReadsNewIssueSettings},
		OnRequestPool: true,
		Read:          routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
})

var Change = routing.Declare(Operations, routing.Operation[ChangeInput, Answer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/settings",
		Description: "Change how this Dispatch is set up. new_issue is the one part that the body can change: it is replaced whole, and null " +
			"gives it its default again. A body without it is refused (400 INVALID_INPUT). Needs the settings scope, as every write of a setting does " +
			"(403 OAUTH_SCOPE_REQUIRED otherwise). Answers the settings as GET /api/v2/settings does for this caller, and a repeat under " +
			"the same Idempotency-Key answers them as they are then.",
	},
	Policy: routing.Policy{
		Caller:     routing.Caller{Kind: routing.CallerSettings},
		Sight:      routing.SightOpenOnly,
		Scope:      routing.ScopeDeployment,
		OwnerRules: []ownerrule.Rule{ownerrule.ReadsNewIssueSettings, ownerrule.WritesNewIssueSettings},
		KeptAnswer: routing.KeptNoProject,
	},
})

type ReadInput struct{ routing.Chain }

type ChangeInput struct {
	routing.Chain
	Body SettingsChange
}

type Answer struct{ Body Settings }

type SettingsChange struct {
	NewIssue *NewIssueChange `json:"new_issue" required:"true" doc:"Replaces the stored label and session. null removes them, so that the values of the server's environment hold again."`
	Actor    *model.Actor    `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
}

// TransformSchema takes new_issue out of what Huma requires, since Huma refuses null for a required object. The document
// still requires new_issue, by its tag, and the handler refuses a body without it.
func (SettingsChange) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Required = slices.DeleteFunc(schema.Required, func(member string) bool { return member == "new_issue" })
	return schema
}

type NewIssueChange struct {
	Label   string `json:"label" required:"true" doc:"A label that an issue may carry, or empty for none. The space around it is not kept."`
	Session string `json:"session" required:"true" doc:"A session id, or empty for no conversation. Where a session is stored that the caller may not see, an empty one leaves it. The space around it is not kept."`
}

type Settings struct {
	NewIssue  NewIssue  `json:"new_issue" doc:"What the search bar files a person's unmatched words as. Until PATCH /api/v2/settings stores it, DISPATCH_NEW_ISSUE_LABEL and DISPATCH_NEW_ISSUE_SESSION give its values."`
	TextModel TextModel `json:"text_model"`
	*BrokerPart
	Push    *Push    `json:"push,omitempty"`
	LeftOut []string `json:"left_out" nullable:"false" enum:"credential_broker,push" doc:"The parts that the caller's credential may not read, which the answer does not hold."`
}

// BrokerPart is embedded, so that an answer can leave credential_broker out and can give it as null too.
type BrokerPart struct {
	CredentialBroker *CredentialBroker `json:"credential_broker" required:"false" doc:"What the credential pages may offer, by the last answer of the secrets broker, for which a request waits at most one second. null while the broker has given none."`
}

type NewIssue struct {
	Label   string `json:"label" doc:"Empty for none."`
	Session string `json:"session" doc:"Empty for none, for a caller who may not see it, and for a limited member whose messages do not reach it."`
}

type TextModel struct {
	ModelConfigured bool `json:"model_configured" doc:"Whether this deployment has a text model."`
}

type CredentialBroker struct {
	MachineCodePage bool `json:"machine_code_page" doc:"Whether the broker serves the device grant, so that a machine can print a code for a person to type. false on a Dispatch with no broker."`
	DispatchSignIn  bool `json:"dispatch_sign_in" doc:"Whether the broker serves a Dispatch sign-in. false on a Dispatch with no broker."`
}

type Push struct {
	PublicKey *string `json:"public_key" doc:"The public key of this deployment's notifications, a base64url uncompressed P-256 point, or null while push is off."`
}
