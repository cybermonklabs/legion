package api_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func kubernetesRegistry(accounts []kubernetes.AccountEntry) (*identity.Registry, error) {
	pods, err := kubernetes.New(kubernetes.Config{Accounts: accounts})
	if err != nil {
		return nil, err
	}
	return identity.NewRegistry([]identity.Provider{pods}, nil)
}

func kubernetesPolicy(accounts []kubernetes.AccountEntry) (*exchange.Set, error) {
	registry, err := kubernetesRegistry(accounts)
	if err != nil {
		return nil, err
	}
	return registry.Policy(), nil
}

func identities(t testing.TB, machines ...google.GoogleEntry) *identity.Registry {
	t.Helper()
	pods, err := kubernetes.New(kubernetes.Config{})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	fleets, err := google.New(google.Config{Machines: machines})
	if err != nil {
		t.Fatalf("google.New: %v", err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods, fleets}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry: %v", err)
	}
	return registry
}

func fleetPolicy(t testing.TB, services map[string]string) *exchange.Set {
	t.Helper()
	var machines []google.GoogleEntry
	for _, account := range slices.Sorted(maps.Keys(services)) {
		machines = append(machines, google.GoogleEntry{Account: account, Service: services[account]})
	}
	return identities(t, machines...).Policy()
}

func kubernetesCaller(t testing.TB, issuer, audience string) identity.CallerVerifier {
	t.Helper()
	provider, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{URL: issuer}}, WaitArm: testwait.BoundArm(t)})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	return provider.CallerVerifier([]string{audience})
}

func googleCaller(t testing.TB, issuer string, keys *oidc.Keys, audience string) identity.CallerVerifier {
	t.Helper()
	provider, err := google.New(google.Config{Issuer: issuer, Keys: keys, Audience: audience})
	if err != nil {
		t.Fatalf("google.New: %v", err)
	}
	return provider.CallerVerifier([]string{audience})
}

func inCluster(address string) identity.Account {
	return identity.Account{Kind: kubernetes.Kind, Address: address}
}

func ofGoogle(address string) identity.Account {
	return identity.Account{Kind: google.Kind, Address: address}
}
