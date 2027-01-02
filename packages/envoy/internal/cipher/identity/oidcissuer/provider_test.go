package oidcissuer_test

import (
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/oidcissuer"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	instanceA = "019a0000-1234-7000-8000-000000000001"
	fixedAcct = "oidc:actors:fixed"
)

// localIssuer is an issuer served by a local discovery server that signs with an ES256 key, and
// the provider that lists it.
type localIssuer struct {
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	provider *oidcissuer.Provider
}

func newLocalIssuer(t *testing.T) localIssuer {
	t.Helper()
	issuer := oidctest.New(t)
	key := oidctest.NewES256Key(t, "es256-key")
	issuer.Publish(key)
	cfg, err := oidcissuer.LoadConfig(env(map[string]string{
		oidcissuer.IssuersSetting:  issuersValue(issuer.URL()),
		oidcissuer.AccountsSetting: account + "=" + project + "=" + person + " " + fixedAcct + "==" + person + "=fixed-session",
	}))
	if err != nil {
		t.Fatalf("LoadConfig(a local issuer) = %v", err)
	}
	cfg.WaitArm = testwait.BoundArm(t)
	provider, err := oidcissuer.New(cfg)
	if err != nil {
		t.Fatalf("New = %v", err)
	}
	return localIssuer{issuer: issuer, key: key, provider: provider}
}

// claims are a workload's token claims: iss, aud, iat and exp from the issuer, and the nested
// object the entry's pointers name, without uid where uid is "".
func (l localIssuer) claims(aud, space, uid string) map[string]any {
	claims := l.issuer.Claims("actor/"+space+"/one", aud)
	nested := map[string]any{"space": space}
	if uid != "" {
		nested["uid"] = uid
	}
	claims["actor.example"] = nested
	return claims
}

func TestTheRegistrationVerifierChecksTheTokenAndReadsItsAccountAndInstance(t *testing.T) {
	local := newLocalIssuer(t)
	verifier := local.provider.PodVerifier(nil)
	if verifier == nil {
		t.Fatal("PodVerifier = nil for a provider of one issuer")
	}
	instances, ok := verifier.(identity.InstanceVerifier)
	if !ok || !instances.TakesIssuer(local.issuer.URL()) || instances.TakesIssuer(local.issuer.URL()+"/") || instances.TakesIssuer("https://elsewhere.example") {
		t.Fatalf("the verifier takes its issuer's exact URL alone; got %T", verifier)
	}
	ctx := testwait.Context(t)
	got, err := verifier.VerifyAccount(ctx, local.issuer.Mint(t, local.key, local.claims(audience, "team-a", instanceA)))
	if err != nil || got.Subject != account || got.PodUID != instanceA || got.Issuer != "actors" || got.Expiry.IsZero() || got.IssuedAt.IsZero() {
		t.Fatalf("VerifyAccount(a valid ES256 token) = %+v, %v; want %s, instance %s, issuer actors and its times", got, err, account, instanceA)
	}
	if pod, err := verifier.Verify(ctx, local.issuer.Mint(t, local.key, local.claims(audience, "team-a", instanceA))); err != nil || pod.PodUID != instanceA {
		t.Errorf("Verify(a valid token) = %+v, %v; want its instance", pod, err)
	}

	other := oidctest.New(t)
	otherKey := oidctest.NewES256Key(t, "es256-key")
	other.Publish(otherKey)
	unpublished := oidctest.NewES256Key(t, "es256-key")
	expired := local.claims(audience, "team-a", instanceA)
	expired["iat"], expired["exp"] = time.Now().Add(-2*time.Hour).Unix(), time.Now().Add(-time.Hour).Unix()
	worker := local.issuer.Claims("worker/team-a/one", audience)
	worker["worker-for-actor.example"] = map[string]any{"space": "team-a", "uid": instanceA}
	for _, row := range []struct {
		name  string
		token string
		want  error
	}{
		{"another issuer's token", other.Mint(t, otherKey, maps.Clone(other.Claims("actor/team-a/one", audience))), oidc.ErrIssuer},
		{"a token signed with a key the issuer does not publish", local.issuer.Mint(t, unpublished, local.claims(audience, "team-a", instanceA)), oidc.ErrSignature},
		{"a token for another audience", local.issuer.Mint(t, local.key, local.claims("https://elsewhere.example", "team-a", instanceA)), oidc.ErrAudience},
		{"an expired token", local.issuer.Mint(t, local.key, expired), oidc.ErrExpired},
		{"a worker's token, which names no account at the entry's claim", local.issuer.Mint(t, local.key, worker), oidc.ErrMalformed},
		{"no token at all", "not-a-token", oidc.ErrMalformed},
	} {
		if _, err := verifier.VerifyAccount(ctx, row.token); !errors.Is(err, row.want) {
			t.Errorf("VerifyAccount(%s) = %v, want %v", row.name, err, row.want)
		}
	}

	bare, err := verifier.VerifyAccount(ctx, local.issuer.Mint(t, local.key, local.claims(audience, "team-a", "")))
	if err != nil || bare.Subject != account || bare.PodUID != "" {
		t.Errorf("VerifyAccount(a token naming no instance) = %+v, %v; want its account and no instance, for the rule to refuse", bare, err)
	}
	if _, err := verifier.Verify(ctx, local.issuer.Mint(t, local.key, local.claims(audience, "team-a", ""))); !errors.Is(err, exchange.ErrNoPodBinding) {
		t.Errorf("Verify(a token naming no instance) = %v, want exchange.ErrNoPodBinding", err)
	}
}

func TestDecideGrantsAMappedAccountItsRegisteredInstance(t *testing.T) {
	local := newLocalIssuer(t)
	// A trade the library has verified, decided with no request context and no raw token: the
	// decision reads nothing beyond the claims, so it asks no Workspace directory, no cluster and
	// no other service.
	decide := func(claims map[string]any, session string, projects ...string) (exchange.Claims, error) {
		return local.provider.Decide(identity.Trade{TokenType: oidcissuer.SubjectTokenType, Subject: claims, Session: session, Projects: projects})
	}
	got, err := decide(local.claims(audience, "team-a", instanceA), "actor-session-1")
	if err != nil {
		t.Fatalf("Decide(a mapped account's token) = %v", err)
	}
	if got.Principal != "account:"+account || got.Person != person || len(got.Projects) != 1 || got.Projects[0] != project ||
		got.Session != "actor-session-1" || got.Instance != instanceA || got.Scope != exchange.ProjectScopeNamed || got.PersonPod || got.SandboxUID != "" {
		t.Errorf("Decide = %+v, want the entry's person and project, the session asked for and the instance as Instance", got)
	}
	fixed := local.claims(audience, "fixed", instanceA)
	if got, err := decide(fixed, ""); err != nil || got.Session != "fixed-session" || got.Instance != "" || got.Person != person || len(got.Projects) != 0 {
		t.Errorf("Decide(a fixed-session account's token) = %+v, %v; want the fixed session, the person, no project and no Instance", got, err)
	}
	wrongIssuer := local.claims(audience, "team-a", instanceA)
	wrongIssuer["iss"] = "https://elsewhere.example"
	for _, row := range []struct {
		name     string
		claims   map[string]any
		session  string
		projects []string
		want     error
	}{
		{"no instance", local.claims(audience, "team-a", ""), "actor-session-1", nil, exchange.ErrNoPodBinding},
		{"an account no entry maps", local.claims(audience, "team-z", instanceA), "actor-session-1", nil, exchange.ErrNoEntry},
		{"another audience", local.claims("https://elsewhere.example", "team-a", instanceA), "actor-session-1", nil, oidc.ErrAudience},
		{"another issuer", wrongIssuer, "actor-session-1", nil, oidc.ErrIssuer},
		{"no session", local.claims(audience, "team-a", instanceA), "", nil, exchange.ErrSessionRequired},
		{"a person's pod's session", local.claims(audience, "team-a", instanceA), "pod/abc", nil, exchange.ErrSessionInvalid},
		{"a daemon's session", local.claims(audience, "team-a", instanceA), "legion-daemon:" + project, nil, exchange.ErrSessionInvalid},
		{"another project", local.claims(audience, "team-a", instanceA), "actor-session-1", []string{"OTHER"}, exchange.ErrProjectsFixed},
		{"another fixed session", fixed, "actor-session-1", nil, exchange.ErrSessionMismatch},
	} {
		if got, err := decide(row.claims, row.session, row.projects...); !errors.Is(err, row.want) {
			t.Errorf("Decide(%s) = %+v, %v; want %v", row.name, got, err, row.want)
		}
	}
	if _, err := local.provider.Decide(identity.Trade{TokenType: "urn:example:other", Subject: local.claims(audience, "team-a", instanceA), Session: "s"}); err == nil {
		t.Error("Decide(another token type) took it, want a refusal")
	}
}

func TestRegistrationRefusesWhatNoInstanceRegisters(t *testing.T) {
	local := newLocalIssuer(t)
	if err := local.provider.Registration(account, instanceA, "actor-session-1"); err != nil {
		t.Fatalf("Registration(a mapped account's instance) = %v, want it taken", err)
	}
	for _, row := range []struct {
		name, account, instance, session string
		want                             error
	}{
		{"no instance", account, "", "actor-session-1", exchange.ErrNoPodBinding},
		{"an account no entry maps", "oidc:actors:team-z", instanceA, "actor-session-1", exchange.ErrNoEntry},
		{"a fixed-session account", fixedAcct, instanceA, "actor-session-1", exchange.ErrSessionFixed},
		{"a name that opens pod/", account, instanceA, "pod/abc", exchange.ErrSessionInvalid},
		{"a Legion daemon's name", account, instanceA, "legion-daemon:" + project, exchange.ErrSessionInvalid},
		{"no name", account, instanceA, "", exchange.ErrSessionInvalid},
	} {
		if err := local.provider.Registration(row.account, row.instance, row.session); !errors.Is(err, row.want) {
			t.Errorf("Registration(%s) = %v, want %v", row.name, err, row.want)
		}
	}
}

func TestIssuerNamedHoldsAnAccountToItsOwnIssuer(t *testing.T) {
	local := newLocalIssuer(t)
	if err := local.provider.IssuerNamed(account, local.issuer.URL()); err != nil {
		t.Errorf("IssuerNamed(the account's issuer) = %v, want none", err)
	}
	if err := local.provider.IssuerNamed(account, "https://elsewhere.example"); !errors.Is(err, exchange.ErrIssuerNotNamed) {
		t.Errorf("IssuerNamed(another issuer) = %v, want exchange.ErrIssuerNotNamed", err)
	}
	if err := local.provider.IssuerNamed("oidc:actors:team-z", local.issuer.URL()); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("IssuerNamed(an unlisted account) = %v, want exchange.ErrNoEntry", err)
	}
}

func TestTheProviderSpellsItsTypesAndPrincipals(t *testing.T) {
	local := newLocalIssuer(t)
	types := local.provider.TokenTypes()
	if len(types) != 1 || types[0].Name != oidcissuer.SubjectTokenType || types[0].Issuer != local.issuer.URL() || types[0].Audience != audience ||
		types[0].Keys == nil || types[0].Validate() != nil {
		t.Errorf("TokenTypes(one issuer) = %+v, want the JWT type of the issuer, its audience and keys", types)
	}
	two, err := oidcissuer.LoadConfig(env(map[string]string{
		oidcissuer.IssuersSetting: issuersValue(issuerURL) + " workers=https://workers.example=https://cipher.example:9443=/sub=/uid",
	}))
	if err != nil {
		t.Fatal(err)
	}
	provider, err := oidcissuer.New(two)
	if err != nil {
		t.Fatal(err)
	}
	types = provider.TokenTypes()
	if len(types) != 1 || len(types[0].Issuers) != 2 || types[0].Validate() != nil ||
		types[0].AudienceFor(issuerURL) != audience || types[0].AudienceFor("https://workers.example") != "https://cipher.example:9443" {
		t.Errorf("TokenTypes(two issuers) = %+v, want one type of two issuers, each with its own audience", types)
	}
	if issuers := provider.PodIssuers(); len(issuers) != 2 || issuers[0] != issuerURL || issuers[1] != "https://workers.example" {
		t.Errorf("PodIssuers = %v, want both URLs", issuers)
	}
	none, err := oidcissuer.New(oidcissuer.Config{})
	if err != nil || none.TokenTypes() != nil || none.PodVerifier(nil) != nil || len(none.PodIssuers()) != 0 {
		t.Errorf("a provider of no issuer registers a type or a verifier: %v", err)
	}
	if got := local.provider.Principal(account); got != "account:"+account {
		t.Errorf("Principal(%s) = %q", account, got)
	}
	if got := local.provider.Principal("system:serviceaccount:ns:sa"); got != "" {
		t.Errorf("Principal(a Kubernetes account) = %q, want none", got)
	}
	if _, shares := any(oidcissuer.Config{}).(identity.SharingConfig); shares {
		t.Error("the oidc configuration takes the broker's shared deciders (identity.SharingConfig), through which a provider would reach a person roster or a directory")
	}
}

func TestUnderAnEnforcingFrontAWorkloadPrincipalsTokenOfAnyIssuerTradesNothing(t *testing.T) {
	local := newLocalIssuer(t)
	front, err := rolefront.Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	cfg, err := oidcissuer.LoadConfig(env(map[string]string{
		oidcissuer.IssuersSetting:  issuersValue(local.issuer.URL()),
		oidcissuer.AccountsSetting: account + "=" + project + "=" + person,
	}))
	if err != nil {
		t.Fatalf("LoadConfig = %v", err)
	}
	cfg.WaitArm = testwait.BoundArm(t)
	enforced, err := oidcissuer.New(cfg.WithRoleFront(front).(oidcissuer.Config))
	if err != nil {
		t.Fatalf("New = %v", err)
	}
	const workload = "wp-team-a@example-project.iam.gserviceaccount.com"
	decide := func(p *oidcissuer.Provider, space string) error {
		_, err := p.Decide(identity.Trade{TokenType: oidcissuer.SubjectTokenType, Subject: local.claims(audience, space, instanceA), Session: "actor-session-1"})
		return err
	}
	if err := decide(enforced, workload); !errors.Is(err, identity.ErrWorkloadPrincipal) {
		t.Errorf("Decide(a token whose account claim names a workload principal), the front enforcing = %v, want %v", err, identity.ErrWorkloadPrincipal)
	}
	if err := decide(enforced, "team-a"); err != nil {
		t.Errorf("Decide(a mapped account's token), the front enforcing = %v, want a decision", err)
	}
	if err := decide(local.provider, workload); errors.Is(err, identity.ErrWorkloadPrincipal) {
		t.Errorf("Decide(a workload principal's token), the front off = %v, want the list's refusal and not %v", err, identity.ErrWorkloadPrincipal)
	}
	ctx := testwait.Context(t)
	if _, err := enforced.PodVerifier(nil).VerifyAccount(ctx, local.issuer.Mint(t, local.key, local.claims(audience, workload, instanceA))); !errors.Is(err, identity.ErrWorkloadPrincipal) {
		t.Errorf("VerifyAccount(a workload principal's registration token), the front enforcing = %v, want %v", err, identity.ErrWorkloadPrincipal)
	}
	if _, err := local.provider.PodVerifier(nil).VerifyAccount(ctx, local.issuer.Mint(t, local.key, local.claims(audience, workload, instanceA))); err != nil {
		t.Errorf("VerifyAccount(a workload principal's registration token), the front off = %v, want its account", err)
	}
}

func TestUnderAnEnforcingFrontAnIssuersTokenNeedsItsSubjectAndAGoogleTokenItsVerifiedEmail(t *testing.T) {
	front, err := rolefront.Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	provider := func(issuerURL string, enforce bool) *oidcissuer.Provider {
		t.Helper()
		cfg, err := oidcissuer.LoadConfig(env(map[string]string{
			oidcissuer.IssuersSetting:  issuersValue(issuerURL),
			oidcissuer.AccountsSetting: account + "=" + project + "=" + person,
		}))
		if err != nil {
			t.Fatalf("LoadConfig(%s) = %v", issuerURL, err)
		}
		cfg.WaitArm = testwait.BoundArm(t)
		if enforce {
			cfg = cfg.WithRoleFront(front).(oidcissuer.Config)
		}
		p, err := oidcissuer.New(cfg)
		if err != nil {
			t.Fatalf("New = %v", err)
		}
		return p
	}
	decide := func(p *oidcissuer.Provider, claims map[string]any) error {
		_, err := p.Decide(identity.Trade{TokenType: oidcissuer.SubjectTokenType, Subject: claims, Session: "actor-session-1"})
		return err
	}

	local := newLocalIssuer(t)
	enforced := provider(local.issuer.URL(), true)
	nameless := local.claims(audience, "team-a", instanceA)
	delete(nameless, "sub")
	if err := decide(enforced, nameless); !errors.Is(err, identity.ErrNoSubject) {
		t.Errorf("Decide(a token with no sub), the front enforcing = %v, want %v", err, identity.ErrNoSubject)
	}
	if err := decide(local.provider, nameless); err != nil {
		t.Errorf("Decide(a token with no sub), the front off = %v, want a decision as today", err)
	}
	ctx := testwait.Context(t)
	if _, err := enforced.PodVerifier(nil).VerifyAccount(ctx, local.issuer.Mint(t, local.key, nameless)); !errors.Is(err, identity.ErrNoSubject) {
		t.Errorf("VerifyAccount(a registration token with no sub), the front enforcing = %v, want %v", err, identity.ErrNoSubject)
	}
	if _, err := local.provider.PodVerifier(nil).VerifyAccount(ctx, local.issuer.Mint(t, local.key, nameless)); err != nil {
		t.Errorf("VerifyAccount(a registration token with no sub), the front off = %v, want its account", err)
	}

	googleToken := func(email, verified any) map[string]any {
		claims := map[string]any{
			"iss": oidc.GoogleIssuer, "aud": audience, "sub": "110000000000000000001",
			"actor.example": map[string]any{"space": "team-a", "uid": instanceA},
		}
		if email != nil {
			claims["email"] = email
		}
		if verified != nil {
			claims["email_verified"] = verified
		}
		return claims
	}
	const workload = "wp-team-a@example-project.iam.gserviceaccount.com"
	const ordinary = "team-a@example-project.iam.gserviceaccount.com"
	googleEnforced := provider(oidc.GoogleIssuer, true)
	for _, c := range []struct {
		name  string
		token map[string]any
		want  error
	}{
		{name: "no email", token: googleToken(nil, nil), want: identity.ErrNoVerifiedEmail},
		{name: "an email whose email_verified is false", token: googleToken(ordinary, false), want: identity.ErrNoVerifiedEmail},
		{name: "an email whose email_verified is the text false", token: googleToken(ordinary, "false"), want: identity.ErrNoVerifiedEmail},
		{name: "an email with no email_verified", token: googleToken(ordinary, nil), want: identity.ErrNoVerifiedEmail},
		{name: "a workload principal's verified email", token: googleToken(workload, true), want: identity.ErrWorkloadPrincipal},
		{name: "a workload principal's verified email in another case", token: googleToken("WP-team-a@example-project.iam.gserviceaccount.com", "true"), want: identity.ErrWorkloadPrincipal},
	} {
		if err := decide(googleEnforced, c.token); !errors.Is(err, c.want) {
			t.Errorf("Decide(a Google-issued token with %s), the front enforcing = %v, want %v", c.name, err, c.want)
		}
	}
	for _, verified := range []any{true, "true"} {
		if err := decide(googleEnforced, googleToken(ordinary, verified)); err != nil {
			t.Errorf("Decide(a Google-issued token with the verified email %s, email_verified %v), the front enforcing = %v, want a decision", ordinary, verified, err)
		}
	}
	if err := decide(provider(oidc.GoogleIssuer, false), googleToken(nil, nil)); err != nil {
		t.Errorf("Decide(a Google-issued token with no email), the front off = %v, want a decision as today", err)
	}
	if err := decide(enforced, local.claims(audience, "team-a", instanceA)); err != nil {
		t.Errorf("Decide(another issuer's token with no email), the front enforcing = %v, want a decision: only Google's tokens need a verified email", err)
	}
}
