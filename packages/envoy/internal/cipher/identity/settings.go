package identity

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

type Shared struct {
	Callers      map[Kind]bool
	SignInDomain string
	NATSServices []NATSService
	ProfilesFile string
	PersonPods   PersonPods
	// RoleFront is the broker's role front and the families it decides (config.Config.RoleFront):
	// a provider whose exchange or registration a family the front decides (RoleFront.Decides)
	// covers reads the role front's headers the API put on the request's context (FrontRolesOf) in
	// place of its lists, and refuses a request that carries none (ErrNoFrontReading). Under an
	// enforcing front, a provider that verifies a Google-issued credential itself refuses one of a
	// workload principal (RefuseWorkloadCredential), whatever the families.
	RoleFront RoleFront
}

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

	// PriorRegistrationAnnotation comes from the same reviewed Sandbox, not the trade's form.
	PriorRegistrationAnnotation string
}

// Attested reports whether the cluster proved the Sandbox of a pod trading under session: the
// broker attests nothing for a trade under another name, since the watch's record, not the pod's
// request, says which session a pod runs.
func (a SandboxAssignment) Attested(session string) bool {
	return session != "" && a.Recorded() == session
}

// Recorded is the session the cluster proved the pod runs, "" where it proved none.
func (a SandboxAssignment) Recorded() string {
	if a.UID == "" {
		return ""
	}
	return a.Session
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

// FrontedConfig is a provider configuration that takes the broker's role front alone
// (Shared.RoleFront), and nothing else the broker shares, so it reaches no person roster and no
// directory.
type FrontedConfig interface {
	WithRoleFront(front rolefront.Front) ProviderConfig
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
