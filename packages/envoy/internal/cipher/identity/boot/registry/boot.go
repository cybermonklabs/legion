// Package registry opens the configured broker identity providers.
package registry

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/oidc"
)

// KeysFunc reads an issuer's published key set at boot, a failed read refusing the boot:
// oidc.NewKeys in production, a seam for a test that must not reach a real issuer.
type KeysFunc func(ctx context.Context, issuer string) (*oidc.Keys, error)

// Boot is what Open built: the registry, the pod verifiers enrollment and the pod-session
// registration route read, and the providers' fields of GET /v1/settings.
type Boot struct {
	Registry *identity.Registry
	// Pods verifies a pod's enrollment token and a service's login token at the pod provider's
	// own audience; nil on a broker told about no cluster.
	Pods identity.PodVerifier
	// PodRegistration verifies a registration's pod token at BROKER_POD_REGISTRATION_AUDIENCE,
	// against the issuer its iss names, on the key sets Pods reads; nil on a broker with no such
	// audience.
	PodRegistration identity.PodVerifier
	// Issuers is the pod provider's issuers, BROKER_K8S_OIDC_ISSUER's in its order: what the
	// enrollment service and the request machine read the issuer a credential or an enrollment
	// records against (oidc.IssuerName); nil on a broker told about no cluster.
	Issuers []oidc.NamedIssuer
	// SettingsFields are the providers' own fields of GET /v1/settings, by JSON name, which the
	// broker merges with its store's (settingsfields.Merge); never nil.
	SettingsFields map[string]string
}

// Open builds every provider of this build from its own settings, in listingRank order, reading
// each issuer's keys once through keysFor, but for the issuers a provider reads itself in the
// background until ctx ends, and the registry of them with the caller verifiers each use is
// authenticated with. A provider refuses an entry it cannot serve as it is built, so two entries
// of different providers that fix one session name are refused for the one built first
// (TestTwoProvidersEntriesAreRefusedForTheWorkflowFirst).
func Open(ctx context.Context, s boot.Settings, keysFor KeysFunc) (Boot, error) {
	read := map[string]*oidc.Keys{}
	keys := func(issuer string) (*oidc.Keys, error) {
		if k, ok := read[issuer]; ok {
			return k, nil
		}
		k, err := keysFor(ctx, issuer)
		if err != nil {
			return nil, err
		}
		read[issuer] = k
		return k, nil
	}
	var b Boot
	count, configs := s.OpeningConfigs()
	providers := make([]identity.Provider, 0, count)
	callers := map[identity.Use][]identity.CallerVerifier{}
	settings := map[string]string{}
	for kind, config := range configs {
		opened, err := config.Open(ctx, keys)
		if err != nil {
			return Boot{}, err
		}
		providers = append(providers, opened.Provider)
		for _, use := range []identity.Use{identity.UseAPI, identity.UseNATS} {
			if verifier, ok := opened.Callers[use]; ok {
				callers[use] = append(callers[use], verifier)
			}
		}
		if opened.Pods != nil {
			b.Pods = opened.Pods
		}
		if opened.PodRegistration != nil {
			b.PodRegistration = opened.PodRegistration
		}
		if opened.Issuers != nil {
			b.Issuers = opened.Issuers
		}
		if err := settingsfields.Merge(settings, opened.Settings); err != nil {
			return Boot{}, fmt.Errorf("identity: the %s provider's settings fields: %w", kind, err)
		}
	}
	registry, err := identity.NewRegistry(providers, callers)
	if err != nil {
		return Boot{}, err
	}
	// Every listed service of the NATS auth service needs its own kind's NATS audience: without
	// it the auth service could not verify that service's token, so a broker that would refuse
	// every one of its connections refuses to start instead. It is checked here, where the
	// verifiers are built, rather than where the settings are read, because a broker that runs
	// no auth service lists no service here and holds none of them to an audience.
	if err := s.CheckNATSAudiences(callers[identity.UseNATS]); err != nil {
		return Boot{}, err
	}
	b.Registry = registry
	b.SettingsFields = settings
	s.LogExchange()
	return b, nil
}
