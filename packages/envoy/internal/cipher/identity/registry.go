package identity

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/oidc"
)

type Registry struct {
	providers []Provider
	byKind    map[Kind]Provider
	types     map[string]registeredType
	order     []string
	callers   map[Use][]CallerVerifier
	pods      PodProvider
	policy    *exchange.Set
}

type registeredType struct {
	tokenType TokenType
	provider  Provider
}

func NewRegistry(providers []Provider, callers map[Use][]CallerVerifier) (*Registry, error) {
	r := &Registry{
		providers: providers,
		byKind:    make(map[Kind]Provider, len(providers)),
		types:     map[string]registeredType{},
		callers:   make(map[Use][]CallerVerifier, len(callers)),
	}
	var listings []exchange.Listing
	for _, p := range providers {
		if _, twice := r.byKind[p.Kind()]; twice {
			return nil, fmt.Errorf("identity: two providers answer the kind %q", p.Kind())
		}
		r.byKind[p.Kind()] = p
		listings = append(listings, p.Listings()...)
		if pods, ok := p.(PodProvider); ok {
			if r.pods != nil {
				return nil, fmt.Errorf("identity: the providers %q and %q both serve pods, and pods are one provider's", r.pods.Kind(), p.Kind())
			}
			r.pods = pods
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
// issuer: the same account name in another cluster is another ServiceAccount.
func (r *Registry) ProjectsForAccount(account, issuer string) ([]string, bool) {
	for _, p := range r.providers {
		principal := p.Principal(account)
		if principal == "" {
			continue
		}
		if listing, listed := r.policy.Listed(principal); !listed || !oidc.NamesIssuer(listing.Issuers, issuer) {
			continue
		}
		if _, projects, ok := r.policy.MappedProjects(principal); ok {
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
