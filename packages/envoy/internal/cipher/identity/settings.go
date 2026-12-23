package identity

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/oidc"
)

type Shared struct {
	Callers      map[Kind]bool
	SignInDomain string
	NATSServices []NATSService
	ProfilesFile string
	PersonPods   PersonPods
}

type PersonPods interface {
	Rostered(issuer, subject string) bool
	PersonOfPod(ctx context.Context, token string, pod PodClaims) (string, error)
}

type NATSService struct {
	Kind Kind
	Name string
}

type Keys func(issuer string) (*oidc.Keys, error)

type Opened struct {
	Provider        Provider
	Callers         map[Use]CallerVerifier
	Settings        map[string]string
	Pods            PodVerifier
	PodRegistration PodVerifier
	Issuers         []oidc.NamedIssuer
}

type ProviderConfig interface {
	Open(ctx context.Context, keys Keys) (Opened, error)
	ExchangeListings() ([]exchange.Listing, error)
	Exchanges() bool
	ExchangeFields() []any
}

type SharingConfig interface {
	WithShared(shared Shared) ProviderConfig
}

type ArmedConfig interface {
	WithWaitArm(arm oidc.WaitArm) ProviderConfig
}

type ServingConfig interface {
	Serves(use Use, site Site) error
}

type PodsServingConfig interface {
	PodsServed(setting string) error
}

type PodAudiencesConfig interface {
	PodAudiences() []string
}

type CheckingConfig interface {
	Check() error
}

type MentioningConfig interface {
	Mentions(account Account) []Mention
}

type IssuerNamingConfig interface {
	EntryIssuers(setting, text, names string) ([]string, error)
}

type ServicingConfig interface {
	Services() []string
}

type NATSAudienceConfig interface {
	NATSAudienceSet() bool
}

type ResultWorkflowsConfig interface {
	ResultWorkflows() bool
}

type LoggingConfig interface {
	LogSettings()
}
