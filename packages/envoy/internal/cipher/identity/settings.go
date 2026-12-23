package identity

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/oidc"
)

// Shared is what the broker's own settings know and no provider's variables say: the kinds of
// account those settings name as callers, the Workspace domain a person signs in from, the
// services the NATS auth service lists and the airlock's profiles file. config builds it once and
// stores it once the sign-in domain is read (boot.Settings.WithShared); every question the broker
// asks a provider that reads any of it is asked of its configuration carrying it
// (SharingConfig.WithShared), and the providers' checks, which run before the sign-in domain is
// read, are asked of one carrying the rest (CheckingConfig).
type Shared struct {
	// Callers is the kinds of the broker's API callers: the accounts BROKER_API_ACCOUNTS names and
	// the edge-listener entries of BROKER_NATS_SERVICES.
	Callers map[Kind]bool
	// SignInDomain is BROKER_SIGNIN_DOMAIN.
	SignInDomain string
	// NATSServices are the services BROKER_NATS_SERVICES lists, each with its kind, on a broker
	// that runs the NATS auth service; none on one that does not, which verifies no NATS token.
	NATSServices []NATSService
	// ProfilesFile is BROKER_PROFILES_FILE, the airlock's profiles, which the github provider's
	// result entries need: their runs are granted a placeholder that only a profile's proxy block
	// makes a write.
	ProfilesFile string
	// PersonPods is the broker's one decision of whom a person's pod acts for
	// (podperson.Persons), which the kubernetes provider's token exchange asks for a pod no entry
	// lists; nil on a broker with no person pods. cipherd hands over the value enrollment reads
	// (boot.Settings.WithPersonPods).
	PersonPods PersonPods
}

// PersonPods is the broker's decision of whom a person's pod acts for (podperson.Persons):
// Rostered reports whether subject, the account of a token of the issuer named issuer, is a
// person's pod's, which no setting names, and PersonOfPodForExchange answers the person the pod's
// own token proves, with the Sandbox the pod belongs to and the session the session watch recorded
// on it, where the cluster proves them, asking the cluster about the actual token.
type PersonPods interface {
	Rostered(issuer, subject string) bool
	PersonOfPodForExchange(ctx context.Context, token string, pod PodClaims) (person string, sandbox SandboxAssignment, err error)
}

// SandboxAssignment is what the pod's cluster proves of the session a pod runs: the UID of the
// controller-owned Sandbox the reviewed pod belongs to, and the session id the session watch
// recorded on that Sandbox, which a move keeps as the moving session's own. It is empty wherever
// the cluster does not prove both, and never holds a value the pod's own trade asked for.
type SandboxAssignment struct {
	UID     string
	Session string
}

// Attested reports whether the cluster proved the Sandbox of a pod trading under session: the
// broker attests nothing for a trade under another name, since the watch's record, not the pod's
// request, says which session a pod runs.
func (a SandboxAssignment) Attested(session string) bool {
	return a.UID != "" && a.Session != "" && a.Session == session
}

// NATSService is one listed service of the NATS auth service: the kind of account its token
// names, and the entry's name in a refusal.
type NATSService struct {
	Kind Kind
	Name string
}

// Keys reads an issuer's published key set at boot, before the broker serves, and a failed read
// refuses the boot. The broker reads an issuer through it once a boot, however many providers or
// verifiers that issuer's tokens serve. A provider whose issuers must not stop the boot reads
// them itself, in the background, and asks Keys for none of them.
type Keys func(issuer string) (*oidc.Keys, error)

// Opened is what one provider's configuration built: the provider itself, its caller verifier for
// each use its settings give it an audience for, its own fields of GET /v1/settings
// (settingsfields.Of of the provider's SettingsFields struct; nil for a provider that answers
// none) and, from the pod provider, the verifiers of a pod's own tokens.
type Opened struct {
	Provider Provider
	Callers  map[Use]CallerVerifier
	Settings map[string]string
	// Pods verifies a pod's enrollment token and a service's login token at the pod provider's
	// own audiences; nil from every other provider and from one told about no cluster.
	Pods PodVerifier
	// PodRegistration verifies the pod token a registration carries, at the audience
	// BROKER_POD_REGISTRATION_AUDIENCE names; nil where no setting names one.
	PodRegistration PodVerifier
	// Issuers is the pod provider's issuers, in its settings' order, by which a row that records
	// the URL of the issuer whose token made it is read as that issuer's name (oidc.IssuerName);
	// nil from every other provider and from one told about no cluster.
	Issuers []oidc.NamedIssuer
}

// ProviderConfig is one provider's own parsed configuration, as the provider's package read it
// from the broker's environment. The broker holds one per registered kind and asks it everything
// it needs of that provider, so no code outside a provider's package names that provider's
// configuration type.
//
// Every configuration builds its provider, lists its exchange identities and says what the boot's
// one token-exchange line shows of it. The questions only some providers answer are the optional
// interfaces below, which the broker asks of the configurations that implement them, so a provider
// declares nothing it has no answer for; a provider's package asserts the ones its configuration
// implements (var _), so a method that drifts from its interface fails to compile there.
type ProviderConfig interface {
	// Open builds the provider from this configuration, reading each issuer's key set through
	// keys or, for an issuer it reads in the background, itself, until ctx ends.
	Open(ctx context.Context, keys Keys) (Opened, error)
	// ExchangeListings lists the provider's exchange identities from this configuration through
	// its own constructor, without reading any issuer's key set, so its listings match Open's.
	// The settings loader reads the fixed session names from them before any provider opens.
	ExchangeListings() ([]exchange.Listing, error)
	// Exchanges reports whether this provider accepts a subject token at all: the boot says the
	// token exchange is unconfigured where no provider does.
	Exchanges() bool
	// ExchangeFields is what the boot's token-exchange line says of this provider.
	ExchangeFields() []any
}

// SharingConfig is a configuration that reads what the broker's own settings know: WithShared
// answers it carrying them.
type SharingConfig interface {
	WithShared(shared Shared) ProviderConfig
}

// ArmedConfig is the configuration of a provider that reads its issuers itself rather than through
// Keys, at its boot and in the background: WithWaitArm answers it with arm as the wait arm of those
// reads (oidc.WithWaitArm). WithWaitArm(nil) answers a configuration its package loaded, or its
// zero value, unchanged: boot.Settings hands its arm to each configuration it answers, nil where
// none is set (boot.Settings.WithWaitArm).
type ArmedConfig interface {
	WithWaitArm(arm oidc.WaitArm) ProviderConfig
}

// ServingConfig is the configuration of a provider whose accounts the broker's settings name as
// callers: Serves answers nil where it verifies a caller of that use, and its own sentence, naming
// the variable its tokens need, where it does not.
type ServingConfig interface {
	Serves(use Use, site Site) error
}

// PodsServingConfig is the pod provider's: PodsServed answers nil where it trusts a cluster, and,
// for a setting about pods, its sentence naming what a pod's token needs where it does not.
type PodsServingConfig interface {
	PodsServed(setting string) error
}

// PodAudiencesConfig is the pod provider's: PodAudiences answers every audience it takes a pod's
// token for, each once, so a caller that shows a pod's token to its cluster (a TokenReview) names
// them all and names no provider.
type PodAudiencesConfig interface {
	PodAudiences() []string
}

// CheckingConfig holds its own settings to what the broker's settings hold: Check answers its
// refusal. config runs Check before it reads the sign-in domain, so Check reads none
// (Shared.SignInDomain is empty then).
type CheckingConfig interface {
	Check() error
}

// MentioningConfig answers every place its settings name an account.
type MentioningConfig interface {
	Mentions(account Account) []Mention
}

// IssuerNamingConfig is the configuration of a provider whose accounts the broker's own settings
// name as callers (BROKER_API_ACCOUNTS, BROKER_SERVICE_LOGINS, BROKER_NATS_SERVICES), each entry of
// which may end with the names of the issuers its account's token is taken from:
// =<issuer name>[,<issuer name>…]. The setting cuts that field off its entry; the provider of the
// account's kind reads it.
type IssuerNamingConfig interface {
	// EntryIssuers answers the names of the issuers whose tokens an account of setting's entry
	// text is taken from: those names, the entry's field after its account as written, or, for
	// an entry that writes none (names ""), the provider's own default. It refuses, in the
	// provider's words naming setting and text, names its issuers cannot answer.
	EntryIssuers(setting, text, names string) ([]string, error)
}

// ServicingConfig answers the services its entries register as owners of secrets.
type ServicingConfig interface {
	Services() []string
}

// NATSAudienceConfig reports whether its own NATS audience setting carries a value.
type NATSAudienceConfig interface {
	NATSAudienceSet() bool
}

// ResultWorkflowsConfig reports whether it lists callers whose tokens write only the results of
// their project's spec checks.
type ResultWorkflowsConfig interface {
	ResultWorkflows() bool
}

// LoggingConfig writes the boot lines its own settings turn on.
type LoggingConfig interface {
	LogSettings()
}
