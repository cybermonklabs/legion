package enroll

import (
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
)

func registryOf(machines []google.GoogleEntry) *identity.Registry {
	pods, err := kubernetes.New(kubernetes.Config{})
	if err != nil {
		panic(err)
	}
	fleets, err := google.New(google.Config{Machines: machines})
	if err != nil {
		panic(err)
	}
	runs, err := github.New(github.Config{})
	if err != nil {
		panic(err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods, fleets, runs}, nil)
	if err != nil {
		panic(err)
	}
	return registry
}

func fleets(services map[string]string) *exchange.Set {
	var machines []google.GoogleEntry
	for _, account := range slices.Sorted(maps.Keys(services)) {
		machines = append(machines, google.GoogleEntry{Account: account, Service: services[account]})
	}
	return registryOf(machines).Policy()
}

type podDecisions struct{ provider *kubernetes.Provider }

func (p podDecisions) Pod(token map[string]any, session string, projects []string) (exchange.Claims, error) {
	return p.provider.Decide(identity.Trade{TokenType: kubernetes.SubjectTokenType, Subject: token, Session: session, Projects: projects})
}

func kubernetesPods(accounts []kubernetes.AccountEntry) (podDecisions, error) {
	provider, err := kubernetes.New(kubernetes.Config{Accounts: accounts})
	return podDecisions{provider: provider}, err
}
