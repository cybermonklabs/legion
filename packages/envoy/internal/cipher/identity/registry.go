package identity

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
)

// Registry is the identity providers of one broker, in the order given, with the caller verifiers it
// authenticates each use's callers with and the listed identities of every provider. It is
// immutable once built.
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

// NewRegistry builds the registry of providers, in the order given, and callers, kept in the
// order given. The order of providers is the order their listed identities join the exchange's
// policy, which decides which of two entries that fix one session name a refusal names first, and
// the order ReadSubject asks them in; the boot passes them in that order (listingRank). It refuses
// a kind two providers answer, a token type two providers register, two pod providers, a type
// configured in part (TokenType.Validate), and a type that mints a launcher credential from a
// provider that writes no launcher subject (LauncherProvider), and it composes every provider's
// Listings into one exchange.Set.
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
			// A trade of a launcher type mints a credential keyed by the subject its provider
			// writes, so a provider that writes none could only key it by "".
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

// Providers is every provider, in the order given. The slice is the caller's own.
func (r *Registry) Providers() []Provider { return append([]Provider(nil), r.providers...) }

// Provider is the provider of kind, and false for a kind this registry does not hold.
func (r *Registry) Provider(kind Kind) (Provider, bool) {
	p, ok := r.byKind[kind]
	return p, ok
}

// TokenType is the registered type name and its provider, configured or not, and false for a name
// no provider registers.
func (r *Registry) TokenType(name string) (TokenType, Provider, bool) {
	registered, ok := r.types[name]
	return registered.tokenType, registered.provider, ok
}

// TokenTypes is every configured type, in the providers' order and then each one's own: the ones
// the exchange registers with the library.
func (r *Registry) TokenTypes() []TokenType {
	var types []TokenType
	for _, name := range r.order {
		if tt := r.types[name].tokenType; tt.Configured() {
			types = append(types, tt)
		}
	}
	return types
}

// TokenTypeNames is every registered type's name, configured or not, split into the subject types
// and the actor-only ones: what the exchange client may present.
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

// Policy is every provider's listed identities as one set.
func (r *Registry) Policy() *exchange.Set { return r.policy }

// Callers is the verifiers use's callers are authenticated with, in the order given. The slice is
// the caller's own.
func (r *Registry) Callers(use Use) []CallerVerifier {
	return append([]CallerVerifier(nil), r.callers[use]...)
}

// Pods is the provider that serves pods, nil without one.
func (r *Registry) Pods() PodProvider { return r.pods }

// ReadSubject asks each provider that mints a launcher credential (LauncherProvider), in the
// order given (listingRank), to read subject and answers the first that claims it, and
// SubjectOther, with nothing filled, when none does — which is every subject on a broker whose
// providers mint none.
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

// MappedForAccount is the person and the projects this configuration gives a token minted for one
// account (exchange.Set.MappedProjects), and false for an account no provider's listing names.
// The account is written as a deployment writes one (config.ParseAccount):
// "system:serviceaccount:<namespace>:<name>" is the Kubernetes provider's, any other spelling its
// own provider's, and each provider spells the principal its listings are keyed by
// (Provider.Principal). It reads the one policy the providers' listings build, so a grant made
// from this answer and the token of that account cannot disagree: the token exchange holds that
// token's projects to what Dispatch says its person may see, and a reader of this answer can ask
// Dispatch about the same person. A workflow is no account and is answered false.
func (r *Registry) MappedForAccount(account string) (person string, projects []string, ok bool) {
	for _, p := range r.providers {
		if principal := p.Principal(account); principal != "" {
			if person, projects, ok := r.policy.MappedProjects(principal); ok {
				return person, projects, true
			}
		}
	}
	return "", nil, false
}

// PodPrincipal is the pod provider's principal of account, "" with no pod provider.
func (r *Registry) PodPrincipal(account string) string {
	if r.pods == nil {
		return ""
	}
	return r.pods.Principal(account)
}
