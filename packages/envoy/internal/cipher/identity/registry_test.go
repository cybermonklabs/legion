package identity_test

import (
	"context"
	"crypto"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
)

type stub struct {
	kind     identity.Kind
	types    []identity.TokenType
	listings []exchange.Listing
	subjects map[string]identity.Subject
}

func (s stub) Kind() identity.Kind              { return s.kind }
func (s stub) TokenTypes() []identity.TokenType { return s.types }
func (s stub) Listings() []exchange.Listing     { return s.listings }
func (s stub) Principal(address string) string  { return string(s.kind) + ":" + address }
func (s stub) Decide(identity.Trade) (exchange.Claims, error) {
	return exchange.Claims{}, nil
}
func (s stub) LauncherSubject(identity.Trade, exchange.Claims, string) (string, string) {
	return "", ""
}
func (s stub) ReadSubject(subject string) (identity.Subject, bool) {
	read, ok := s.subjects[subject]
	return read, ok
}

type stubPods struct {
	stub
	issuers []string
}

func (stubPods) PodVerifier([]string) identity.PodVerifier          { return nil }
func (stubPods) Registration(account, podUID, session string) error { return nil }
func (stubPods) IssuerNamed(account, issuer string) error           { return nil }
func (s stubPods) PodIssuers() []string                             { return s.issuers }

func configured(name string) identity.TokenType {
	return identity.TokenType{Name: name, Issuer: "https://issuer.example", Audience: "broker", Keys: keys{}, Tolerance: time.Hour}
}

type keys struct{}

func (keys) Key(context.Context, string, string) (crypto.PublicKey, error) { return nil, nil }

func TestNewRegistryRefusesAKindTwice(t *testing.T) {
	_, err := identity.NewRegistry([]identity.Provider{stub{kind: "stub"}, stub{kind: "stub"}}, nil)
	if err == nil || !strings.Contains(err.Error(), `"stub"`) {
		t.Fatalf("NewRegistry(one kind twice) = %v, want a refusal naming \"stub\"", err)
	}
}

func TestNewRegistryRefusesATokenTypeTwoProvidersRegister(t *testing.T) {
	const urn = "urn:example:params:oauth:token-type:shared"
	_, err := identity.NewRegistry([]identity.Provider{
		stub{kind: "one", types: []identity.TokenType{configured(urn)}},
		stub{kind: "two", types: []identity.TokenType{{Name: urn}}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), urn) {
		t.Fatalf("NewRegistry(a type two providers register) = %v, want a refusal naming %s", err, urn)
	}
}

func TestNewRegistryRefusesAPodIssuerTwoProvidersName(t *testing.T) {
	const url = "https://issuer.example"
	_, err := identity.NewRegistry([]identity.Provider{
		stubPods{stub: stub{kind: "one"}, issuers: []string{url}},
		stubPods{stub: stub{kind: "two"}, issuers: []string{"https://other.example", url}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), `"one"`) || !strings.Contains(err.Error(), `"two"`) || strings.Contains(err.Error(), url) {
		t.Fatalf("NewRegistry(two pod providers naming one issuer) = %v, want a refusal naming both kinds and not the URL", err)
	}
}

func TestPodsOfFindsTheProviderOfAnIssuerAndPodsIsTheFirst(t *testing.T) {
	first := stubPods{stub: stub{kind: "first"}, issuers: []string{"https://cluster.example"}}
	second := stubPods{stub: stub{kind: "second"}, issuers: []string{"https://actors.example", "https://workers.example"}}
	registry, err := identity.NewRegistry([]identity.Provider{stub{kind: "plain"}, first, second}, nil)
	if err != nil {
		t.Fatalf("NewRegistry(two pod providers of distinct issuers) = %v, want it composed", err)
	}
	if pods := registry.Pods(); pods == nil || pods.Kind() != "first" {
		t.Errorf("Pods() = %v, want the first pod provider, first", pods)
	}
	for issuer, want := range map[string]identity.Kind{
		"https://cluster.example": "first", "https://actors.example": "second", "https://workers.example": "second",
	} {
		if pods, ok := registry.PodsOf(issuer); !ok || pods.Kind() != want {
			t.Errorf("PodsOf(%s) = %v, %t; want %s", issuer, pods, ok, want)
		}
	}
	for _, issuer := range []string{"", "https://cluster.example/", "https://elsewhere.example"} {
		if pods, ok := registry.PodsOf(issuer); ok {
			t.Errorf("PodsOf(%q) = %s, want none: an issuer is named by its exact URL", issuer, pods.Kind())
		}
	}
}

func TestTokenTypesAreTheConfiguredOnes(t *testing.T) {
	registry, err := identity.NewRegistry([]identity.Provider{stub{kind: "stub", types: []identity.TokenType{
		configured("urn:example:configured"),
		{Name: "urn:example:unconfigured"},
		func() identity.TokenType {
			actor := configured("urn:example:actor")
			actor.ActorOnly = true
			return actor
		}(),
	}}}, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	var names []string
	for _, tt := range registry.TokenTypes() {
		names = append(names, tt.Name)
	}
	if want := []string{"urn:example:configured", "urn:example:actor"}; !slices.Equal(names, want) {
		t.Errorf("TokenTypes() = %v, want %v: the configured ones alone", names, want)
	}
	subject, actor := registry.TokenTypeNames()
	if want := []string{"urn:example:configured", "urn:example:unconfigured"}; !slices.Equal(subject, want) {
		t.Errorf("TokenTypeNames() subject = %v, want %v: every registered subject type", subject, want)
	}
	if want := []string{"urn:example:actor"}; !slices.Equal(actor, want) {
		t.Errorf("TokenTypeNames() actor = %v, want %v", actor, want)
	}
	if tt, provider, ok := registry.TokenType("urn:example:unconfigured"); !ok || tt.Configured() || provider.Kind() != "stub" {
		t.Errorf("TokenType(unconfigured) = %+v, %v, %t; want the unconfigured type of stub", tt, provider, ok)
	}

	half := identity.TokenType{Name: "urn:example:half", Issuer: "https://issuer.example"}
	_, err = identity.NewRegistry([]identity.Provider{stub{kind: "stub", types: []identity.TokenType{half}}}, nil)
	if err == nil || err.Error() != half.Validate().Error() || !strings.Contains(err.Error(), "urn:example:half") {
		t.Fatalf("NewRegistry(a type with an issuer alone) = %v, want Validate's refusal naming the type", err)
	}
}

func TestReadSubjectAsksEachProviderInTheOrderGivenAndAnswersOtherForNone(t *testing.T) {
	first := identity.Subject{Kind: identity.SubjectMachine, Account: identity.Account{Kind: "first", Address: "a"}, Principal: "first:a"}
	second := identity.Subject{Kind: identity.SubjectSignIn, Account: identity.Account{Kind: "second", Address: "a"}, Principal: "second:a"}
	registry, err := identity.NewRegistry([]identity.Provider{
		stub{kind: "first", subjects: map[string]identity.Subject{"both": first}},
		stub{kind: "second", subjects: map[string]identity.Subject{"both": second, "second only": second}},
	}, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if got := registry.ReadSubject("both"); got != first {
		t.Errorf("ReadSubject(a subject both claim) = %+v, want the first provider's %+v", got, first)
	}
	if got := registry.ReadSubject("second only"); got != second {
		t.Errorf("ReadSubject(a subject the second claims) = %+v, want %+v", got, second)
	}
	if got := registry.ReadSubject("nobody's"); got != (identity.Subject{Kind: identity.SubjectOther}) {
		t.Errorf("ReadSubject(a subject no provider claims) = %+v, want SubjectOther with nothing filled", got)
	}
}

type stubCloud struct{ stub }

func (stubCloud) CloudProject(subject, host string) string { return subject + " on " + host }

// Control: ask every provider rather than the one that claims the subject, and the subject both
// claim is answered by the second.
func TestCloudProjectIsAskedOfTheProviderThatClaimsTheSubject(t *testing.T) {
	first := identity.Subject{Kind: identity.SubjectMachine, Account: identity.Account{Kind: "first", Address: "a"}}
	second := identity.Subject{Kind: identity.SubjectMachine, Account: identity.Account{Kind: "second", Address: "a"}}
	registry, err := identity.NewRegistry([]identity.Provider{
		stub{kind: "first", subjects: map[string]identity.Subject{"both": first}},
		stubCloud{stub{kind: "second", subjects: map[string]identity.Subject{"both": second, "second only": second}}},
	}, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	for subject, want := range map[string]string{"both": "", "second only": "second only on host", "nobody's": ""} {
		if got := registry.CloudProject(subject, "host"); got != want {
			t.Errorf("CloudProject(%q) = %q, want %q", subject, got, want)
		}
	}
}

func TestPolicyListsEveryProvidersListings(t *testing.T) {
	listing := exchange.Listing{Where: "stub entry 1", Principal: "stub:listed", Person: "ada@example.com", Project: "ACME", Service: "fleet"}
	registry, err := identity.NewRegistry([]identity.Provider{
		stub{kind: "other", listings: []exchange.Listing{{Where: "other entry 1", Principal: "other:listed"}}},
		stub{kind: "stub", listings: []exchange.Listing{listing}},
	}, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if got, ok := registry.Policy().Listed("stub:listed"); !ok || !reflect.DeepEqual(got, listing) {
		t.Errorf("Policy().Listed(stub:listed) = %+v, %t; want %+v", got, ok, listing)
	}
	if _, ok := registry.Policy().Listed("other:listed"); !ok {
		t.Error("Policy().Listed(other:listed) = false, want the other provider's listing")
	}
	if person, projects, ok := registry.Policy().MappedProjects("stub:listed"); !ok || person != "ada@example.com" || !slices.Equal(projects, []string{"ACME"}) {
		t.Errorf("Policy().MappedProjects(stub:listed) = %q, %v, %t; want ada@example.com, [ACME]", person, projects, ok)
	}
}

type plain struct {
	kind  identity.Kind
	types []identity.TokenType
}

func (p plain) Kind() identity.Kind              { return p.kind }
func (p plain) TokenTypes() []identity.TokenType { return p.types }
func (p plain) Listings() []exchange.Listing     { return nil }
func (p plain) Principal(address string) string  { return string(p.kind) + ":" + address }
func (p plain) Decide(identity.Trade) (exchange.Claims, error) {
	return exchange.Claims{}, nil
}

func TestALauncherTypeNeedsAProviderThatWritesItsSubject(t *testing.T) {
	for _, launcher := range []identity.Launcher{identity.LauncherMachine, identity.LauncherSignIn} {
		tt := configured("urn:example:launcher")
		tt.Launcher = launcher
		_, err := identity.NewRegistry([]identity.Provider{plain{kind: "plain", types: []identity.TokenType{tt}}}, nil)
		if err == nil || !strings.Contains(err.Error(), `"plain"`) || !strings.Contains(err.Error(), "urn:example:launcher") {
			t.Errorf("NewRegistry(a launcher type, launcher %v, of a provider that writes no subject) = %v, want the refusal naming the provider and the type", launcher, err)
		}
		if _, err := identity.NewRegistry([]identity.Provider{stub{kind: "writes", types: []identity.TokenType{tt}}}, nil); err != nil {
			t.Errorf("NewRegistry(the same type of a provider that writes its subject) = %v, want it taken", err)
		}
	}
	if _, err := identity.NewRegistry([]identity.Provider{plain{kind: "plain", types: []identity.TokenType{configured("urn:example:plain")}}}, nil); err != nil {
		t.Errorf("NewRegistry(a type that mints no launcher credential) = %v, want it taken", err)
	}
}

// stubInstances is a pod provider whose workloads are instances: Instances answers verifier,
// nil for one that lists no issuer.
type stubInstances struct {
	stubPods
	verifier identity.InstanceVerifier
}

func (s stubInstances) Instances() identity.InstanceVerifier { return s.verifier }

type stubInstanceVerifier struct{ iss string }

func (v stubInstanceVerifier) Verify(context.Context, string) (identity.PodClaims, error) {
	return identity.PodClaims{}, nil
}

func (v stubInstanceVerifier) VerifyAccount(context.Context, string) (identity.AccountClaims, error) {
	return identity.AccountClaims{}, nil
}

func (v stubInstanceVerifier) TakesIssuer(iss string) bool { return iss == v.iss }

// The pod-session route reads the instance verifiers from the registry, so a server needs no
// setting of its own to take an OIDC workload's token.
func TestTheRegistryGathersTheInstanceVerifiersOfItsProviders(t *testing.T) {
	actors := stubInstanceVerifier{iss: "https://actors.example"}
	registry, err := identity.NewRegistry([]identity.Provider{
		stubPods{stub: stub{kind: "cluster"}, issuers: []string{"https://cluster.example"}},
		stubInstances{stubPods: stubPods{stub: stub{kind: "actors"}, issuers: []string{actors.iss}}, verifier: actors},
		stubInstances{stubPods: stubPods{stub: stub{kind: "unlisted"}}},
	}, nil)
	if err != nil {
		t.Fatalf("NewRegistry = %v, want it composed", err)
	}
	if got := registry.Instances(); len(got) != 1 || !got[0].TakesIssuer(actors.iss) {
		t.Fatalf("Instances() = %v, want the one verifier of the provider that lists an issuer", got)
	}
	var none *identity.Registry
	if got := none.Instances(); got != nil {
		t.Fatalf("a nil registry's Instances() = %v, want none", got)
	}
}
