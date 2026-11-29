package identity

import "github.com/sjawhar/envoy/internal/oidc"

// Shared is what the broker's own settings know and no provider's variables say: the kinds of
// account those settings name as callers, the Workspace domain a person signs in from, the
// services the NATS auth service lists and the airlock's profiles file. The broker hands it to
// each provider once, which answers with its configuration carrying it (ProviderConfig.WithShared
// on the providers that read any of it), so every later question reads one configuration.
type Shared struct {
	// Callers is the kinds BROKER_API_ACCOUNTS and BROKER_NATS_SERVICES name.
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
}

// NATSService is one listed service of the NATS auth service: the kind of account its token
// names, and the entry's name in a refusal.
type NATSService struct {
	Kind Kind
	Name string
}

// Keys reads an issuer's published key set. The broker reads an issuer once a boot, however many
// providers or verifiers that issuer's tokens serve.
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
}

// ProviderConfig is one provider's own parsed configuration, as the provider's package read it
// from the broker's environment. The broker holds one per registered kind and asks it everything
// it needs of that provider, so no code outside a provider's package names that provider's
// configuration type.
//
// Every configuration builds its provider and says what the boot's one token-exchange line shows
// of it. The questions only some providers answer are optional interfaces, which the broker asks
// of the configurations that implement them, so a provider declares nothing it has no answer for:
//
//	WithShared(Shared) ProviderConfig  the configuration carrying what the broker's settings know
//	Serves(Use, Site) error            whether it verifies a caller of that use, in its own words
//	PodsServed(setting string) error   whether it trusts a cluster, for a setting about pods
//	Check() error                      its own rule against what the broker's settings hold
//	Mentions(Account) []Mention        every place its settings name that account
//	Services() []string                the services its entries name
//	NATSAudienceSet() bool             whether its own NATS audience setting carries a value
//	ResultWorkflows() bool             whether it lists callers that write only spec-check results
//	LogSettings()                      the boot lines its own settings turn on
type ProviderConfig interface {
	// Open builds the provider from this configuration, reading each issuer's key set through
	// keys.
	Open(keys Keys) (Opened, error)
	// Exchanges reports whether this provider accepts a subject token at all: the boot says the
	// token exchange is unconfigured where no provider does.
	Exchanges() bool
	// ExchangeFields is what the boot's token-exchange line says of this provider.
	ExchangeFields() []any
}
