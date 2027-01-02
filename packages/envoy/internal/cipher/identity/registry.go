package identity

import (
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
)

type Registry struct {
	providers []Provider
	byKind    map[Kind]Provider
	types     map[string]registeredType
	order     []string
	callers   map[Use][]CallerVerifier
	pods      PodProvider
	podsOf    map[string]PodProvider
	instances []InstanceVerifier
	policy    *exchange.Set
}

type registeredType struct {
	tokenType TokenType
	provider  Provider
}

// NewRegistry composes providers, in the order the boot lists them. More than one may serve
// pod-style tokens (PodProvider): Pods is the first of them, the Kubernetes provider wherever the
// build holds it, and PodsOf finds the one whose issuer signed a registration's token. An issuer URL
// two pod providers both name is refused, since a token of it would have two providers' rules.
func NewRegistry(providers []Provider, callers map[Use][]CallerVerifier) (*Registry, error) {
	r := &Registry{
		providers: providers,
		byKind:    make(map[Kind]Provider, len(providers)),
		types:     map[string]registeredType{},
		callers:   make(map[Use][]CallerVerifier, len(callers)),
		podsOf:    map[string]PodProvider{},
	}
	var listings []exchange.Listing
	for _, p := range providers {
		if _, twice := r.byKind[p.Kind()]; twice {
			return nil, fmt.Errorf("identity: two providers answer the kind %q", p.Kind())
		}
		r.byKind[p.Kind()] = p
		listings = append(listings, p.Listings()...)
		if pods, ok := p.(PodProvider); ok {
			if r.pods == nil {
				r.pods = pods
			}
			for _, issuer := range pods.PodIssuers() {
				if other, twice := r.podsOf[issuer]; twice && other.Kind() != p.Kind() {
					return nil, fmt.Errorf("identity: the providers %q and %q both name one pod issuer URL, and an issuer's tokens are one provider's", other.Kind(), p.Kind())
				}
				r.podsOf[issuer] = pods
			}
			if source, ok := p.(InstanceSource); ok {
				if verifier := source.Instances(); verifier != nil {
					r.instances = append(r.instances, verifier)
				}
			}
		}
		for _, tt := range p.TokenTypes() {
			if other, twice := r.types[tt.Name]; twice {
				return nil, fmt.Errorf("identity: the providers %q and %q both register the token type %s", other.provider.Kind(), p.Kind(), tt.Name)
			}
			if err := tt.Validate(); err != nil {
				return nil, err
			}
			if _, writes := p.(LauncherProvider); tt.Launcher != LauncherNone && !writes {
				return nil, fmt.Errorf("identity: the provider %q registers the token type %s, which mints a launcher credential, and writes no launcher subject (identity.LauncherProvider)", p.Kind(), tt.Name)
			}
			r.types[tt.Name] = registeredType{tokenType: tt, provider: p}
			r.order = append(r.order, tt.Name)
		}
	}
	for use, verifiers := range callers {
		r.callers[use] = append([]CallerVerifier(nil), verifiers...)
	}
	policy, err := exchange.NewSet(listings)
	if err != nil {
		return nil, err
	}
	r.policy = policy
	return r, nil
}

func (r *Registry) Providers() []Provider { return append([]Provider(nil), r.providers...) }

func (r *Registry) Provider(kind Kind) (Provider, bool) {
	p, ok := r.byKind[kind]
	return p, ok
}

func (r *Registry) TokenType(name string) (TokenType, Provider, bool) {
	registered, ok := r.types[name]
	return registered.tokenType, registered.provider, ok
}

func (r *Registry) TokenTypes() []TokenType {
	var types []TokenType
	for _, name := range r.order {
		if tt := r.types[name].tokenType; tt.Configured() {
			types = append(types, tt)
		}
	}
	return types
}

func (r *Registry) TokenTypeNames() (subject, actor []string) {
	for _, name := range r.order {
		if r.types[name].tokenType.ActorOnly {
			actor = append(actor, name)
		} else {
			subject = append(subject, name)
		}
	}
	return subject, actor
}

func (r *Registry) Policy() *exchange.Set { return r.policy }

func (r *Registry) Callers(use Use) []CallerVerifier {
	return append([]CallerVerifier(nil), r.callers[use]...)
}

func (r *Registry) Pods() PodProvider { return r.pods }

// PodsOf is the pod provider that names the issuer at the URL issuer among its PodIssuers, and
// false where none does.
func (r *Registry) PodsOf(issuer string) (PodProvider, bool) {
	pods, ok := r.podsOf[issuer]
	return pods, ok
}

// Instances are the verifiers of the registration tokens of every provider whose workloads are
// instances an issuer names (InstanceSource), in the providers' order. The pod-session route
// reads them from the registry, so every server built on a registry that lists such an issuer
// takes its workloads' tokens.
func (r *Registry) Instances() []InstanceVerifier {
	if r == nil {
		return nil
	}
	return slices.Clone(r.instances)
}

func (r *Registry) ReadSubject(subject string) Subject {
	for _, p := range r.providers {
		launcher, ok := p.(LauncherProvider)
		if !ok {
			continue
		}
		if read, claimed := launcher.ReadSubject(subject); claimed {
			return read
		}
	}
	return Subject{Kind: SubjectOther}
}

// CloudProject is the Google Cloud project of the VM that a launcher credential of this subject and
// host proves, as the provider that claims the subject reads it. It is empty where no provider
// claims the subject, and where the one that does proves no such project.
func (r *Registry) CloudProject(subject, host string) string {
	provider := r.byKind[r.ReadSubject(subject).Account.Kind]
	if reader, reads := provider.(interface {
		CloudProject(subject, host string) string
	}); reads {
		return reader.CloudProject(subject, host)
	}
	return ""
}

// ProjectsForAccount is the projects that the exchange maps account to, while its entry names
// issuer (exchange.Set.MappedProjectsFrom).
func (r *Registry) ProjectsForAccount(account, issuer string) ([]string, bool) {
	for _, p := range r.providers {
		principal := p.Principal(account)
		if principal == "" {
			continue
		}
		if _, projects, ok := r.policy.MappedProjectsFrom(principal, issuer); ok {
			return projects, true
		}
	}
	return nil, false
}

func (r *Registry) PodPrincipal(account string) string {
	if r.pods == nil {
		return ""
	}
	return r.pods.Principal(account)
}

// MachinePrincipal is the principal of the machine account whose address is account, or "" while no provider
// logs machines in.
func (r *Registry) MachinePrincipal(account string) string {
	for _, p := range r.providers {
		if launcher, ok := p.(LauncherProvider); ok {
			return launcher.Principal(account)
		}
	}
	return ""
}
