package kubernetes_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	scratchWitnessAccount  = "system:serviceaccount:agent-sessions:staging-check-witness"
	scratchWitnessService  = "staging-check-witness"
	scratchWitnessSession  = "staging-check-witness-legion-delivery"
	scratchWitnessPodUID   = "5e1f0c3a-7b2d-4c8e-9a61-0d2f4b7c8e90"
	scratchWitnessIssuer   = "dispatch-stg"
	scratchReaderAccount   = "system:serviceaccount:agent-sessions:staging-check-reader"
	scratchSenderAccount   = "system:serviceaccount:agent-sessions:staging-check-sender"
	scratchReportAccount   = "system:serviceaccount:legion:agent-report"
	scratchEvidenceAccount = "system:serviceaccount:legion:staging-run-evidence"
)

type scratchWitnessRig struct {
	env      map[string]string
	cfg      kubernetes.Config
	pods     *kubernetes.Provider
	registry *identity.Registry
	provider identity.Provider
	tt       identity.TokenType
	iss      string
}

func scratchWitnessLoad(t *testing.T) scratchWitnessRig {
	t.Helper()
	var env map[string]string
	if err := json.Unmarshal([]byte(scratchWitnessStagingBrokerEnvJSON), &env); err != nil {
		t.Fatalf("the embedded staging broker environment: %v", err)
	}
	sum := sha256.Sum256([]byte(scratchWitnessStagingBrokerEnvJSON))
	t.Logf("env: %d variables, source file sha256 %s, embedded constant sha256 %s", len(env), scratchWitnessEnvSHA256, hex.EncodeToString(sum[:]))
	t.Logf("env: BROKER_EXCHANGE_READ_ACCOUNTS=%s", env["BROKER_EXCHANGE_READ_ACCOUNTS"])
	cfg, err := kubernetes.LoadConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("kubernetes.LoadConfig of the rendered staging environment: %v", err)
	}
	pods, err := kubernetes.New(cfg)
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry (the broker's start check of one name per identity): %v", err)
	}
	tt, provider, ok := registry.TokenType(kubernetes.SubjectTokenType)
	if !ok {
		t.Fatalf("the registry routes no provider for %s", kubernetes.SubjectTokenType)
	}
	var iss string
	for _, issuer := range cfg.ExchangeIssuers {
		if issuer.Name == scratchWitnessIssuer {
			iss = issuer.URL
		}
	}
	if iss == "" {
		t.Fatalf("no exchange issuer %s in %+v", scratchWitnessIssuer, cfg.ExchangeIssuers)
	}
	return scratchWitnessRig{env: env, cfg: cfg, pods: pods, registry: registry, provider: provider, tt: tt, iss: iss}
}

func (r scratchWitnessRig) trade(account, uid, session string, projects []string) (exchange.Claims, error) {
	token := podToken(account, uid)
	token["iss"] = r.iss
	token["aud"] = r.cfg.ExchangeAudience
	return r.provider.Decide(identity.Trade{TokenType: kubernetes.SubjectTokenType, Subject: token, Session: session, Projects: projects, Context: context.Background()})
}

func scratchClaimsText(c exchange.Claims) string {
	return "Session=" + c.Session + " Service=" + c.Service + " Scope=" + c.Scope.String() + " Person=" + strings.TrimSpace(c.Person) +
		" Job=" + boolText(c.Job) + " Projects=[" + strings.Join(c.Projects, ",") + "] Principal=" + c.Principal + " Instance=" + c.Instance
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestScratchWitnessStagingTradeAcceptsTheWitnessAlone(t *testing.T) {
	r := scratchWitnessLoad(t)
	t.Logf("rendered: BROKER_K8S_OIDC_AUDIENCE=%v BROKER_EXCHANGE_K8S_AUDIENCE=%q BROKER_POD_REGISTRATION_AUDIENCE=%q BROKER_NATS_K8S_AUDIENCE=%q PodAudiences=%v; %d account entries (job entries included), %d read entries",
		r.cfg.Audiences, r.cfg.ExchangeAudience, r.cfg.PodRegistrationAudience, r.cfg.NATSAudience, r.cfg.PodAudiences(), len(r.cfg.Accounts), len(r.cfg.Reads))
	t.Logf("registry: token type %s takes audience %q from issuer %s (%s)", r.tt.Name, r.tt.Audience, scratchWitnessIssuer, r.tt.Issuer)
	if r.tt.Audience != "legion-broker-exchange" {
		t.Errorf("the exchange's token type takes audience %q, want legion-broker-exchange", r.tt.Audience)
	}

	want := exchange.Claims{Session: scratchWitnessSession, Service: scratchWitnessService, Scope: exchange.ProjectScopeNone, Principal: kubernetes.Principal(scratchWitnessAccount)}
	for _, c := range []struct{ name, uid, session string }{
		{"the witness pod naming its session", scratchWitnessPodUID, scratchWitnessSession},
		{"the witness pod naming no session", scratchWitnessPodUID, ""},
		{"another pod of the witness account naming no session", "0b6f3d2e-1c4a-4f7b-8e9d-2a3c5b7d9e01", ""},
	} {
		got, err := r.trade(scratchWitnessAccount, c.uid, c.session, nil)
		t.Logf("accept: %s -> %s, err=%v", c.name, scratchClaimsText(got), err)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, %v; want exactly %+v", c.name, got, err, want)
		}
		if got.Person != "" || got.Job || len(got.Projects) != 0 || got.Instance != "" || got.LegionStatus || got.IssueCreate || got.PersonPod {
			t.Errorf("%s carries more than a read token: %+v", c.name, got)
		}
	}

	mentions := r.cfg.Mentions(identity.Account{Kind: kubernetes.Kind, Address: scratchWitnessAccount})
	t.Logf("mentions of %s in the rendered settings: %+v", scratchWitnessAccount, mentions)
	if wantMentions := []identity.Mention{{Variable: "BROKER_EXCHANGE_READ_ACCOUNTS", Service: scratchWitnessService, ReadOnly: true}}; !reflect.DeepEqual(mentions, wantMentions) {
		t.Errorf("mentions = %+v, want %+v", mentions, wantMentions)
	}

	for _, c := range []struct {
		name, account, uid, session string
		projects                    []string
		want                        error
	}{
		{"staging-check-reader naming the witness session", scratchReaderAccount, scratchWitnessPodUID, scratchWitnessSession, nil, exchange.ErrSessionMismatch},
		{"staging-check-sender naming the witness session", scratchSenderAccount, scratchWitnessPodUID, scratchWitnessSession, nil, exchange.ErrSessionMismatch},
		{"legion:agent-report naming the witness session", scratchReportAccount, scratchWitnessPodUID, scratchWitnessSession, nil, exchange.ErrSessionMismatch},
		{"legion:staging-run-evidence naming the witness session", scratchEvidenceAccount, scratchWitnessPodUID, scratchWitnessSession, nil, exchange.ErrSessionMismatch},
		{"the witness naming staging-check-reader-legion-delivery", scratchWitnessAccount, scratchWitnessPodUID, "staging-check-reader-legion-delivery", nil, exchange.ErrSessionMismatch},
		{"the witness naming staging-run-evidence", scratchWitnessAccount, scratchWitnessPodUID, "staging-run-evidence", nil, exchange.ErrSessionMismatch},
		{"the witness naming staging-check-witness", scratchWitnessAccount, scratchWitnessPodUID, "staging-check-witness", nil, exchange.ErrSessionMismatch},
		{"a witness token bound to no pod, naming the session", scratchWitnessAccount, "", scratchWitnessSession, nil, exchange.ErrNoPodBinding},
		{"a witness token bound to no pod, naming no session", scratchWitnessAccount, "", "", nil, exchange.ErrNoPodBinding},
		{"the witness naming a project", scratchWitnessAccount, scratchWitnessPodUID, scratchWitnessSession, []string{"INFRA"}, exchange.ErrProjectsNoPerson},
	} {
		got, err := r.trade(c.account, c.uid, c.session, c.projects)
		t.Logf("refuse: %s -> %s, err=%v", c.name, scratchClaimsText(got), err)
		if !errors.Is(err, c.want) {
			t.Errorf("%s = %+v, %v; want %v", c.name, got, err, c.want)
		}
	}

	var fixedElsewhere, needsRegistration []string
	var otherRefusals []string
	for _, listing := range r.pods.Listings() {
		account := strings.TrimPrefix(listing.Principal, "account:")
		got, err := r.trade(account, scratchWitnessPodUID, scratchWitnessSession, nil)
		switch {
		case account == scratchWitnessAccount:
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("every-entry walk: the witness = %+v, %v", got, err)
			}
		case errors.Is(err, exchange.ErrSessionMismatch):
			fixedElsewhere = append(fixedElsewhere, account)
		case err != nil:
			otherRefusals = append(otherRefusals, account+" ("+err.Error()+")")
		case got.Instance != "" && got.Principal != want.Principal:
			needsRegistration = append(needsRegistration, account+" ("+scratchClaimsText(got)+")")
		default:
			t.Errorf("every-entry walk: %s (%s) naming the witness session is answered %s without a pod registration; want a refusal or a claim that needs a pod registration (Instance)", listing.Where, account, scratchClaimsText(got))
		}
	}
	t.Logf("every-entry walk: %d entries listed; %d refused with ErrSessionMismatch (they fix other sessions): %v", len(r.pods.Listings()), len(fixedElsewhere), fixedElsewhere)
	t.Logf("every-entry walk: %d entries refused for another reason: %v", len(otherRefusals), otherRefusals)
	t.Logf("every-entry walk: %d entries fix no session; the policy layer answers them under their own principal with Instance (a pod registration is required, and the token store's reservation holds the name for the witness): %v", len(needsRegistration), needsRegistration)

	var holders []string
	for _, reservation := range r.registry.Policy().Reservations() {
		if reservation.Session == scratchWitnessSession {
			holders = append(holders, reservation.Principal)
		}
	}
	t.Logf("reservations (kubernetes registry) of %s: %v", scratchWitnessSession, holders)
	if !slices.Equal(holders, []string{kubernetes.Principal(scratchWitnessAccount)}) {
		t.Errorf("the principals that hold %s = %v, want the witness alone", scratchWitnessSession, holders)
	}

	settings, err := boot.Load(func(k string) string { return r.env[k] })
	if err != nil {
		t.Errorf("boot.Load of the rendered staging environment: %v", err)
	} else {
		reservations, err := settings.Reservations()
		if err != nil {
			t.Errorf("boot Settings.Reservations: %v", err)
		}
		var bootHolders []string
		for _, reservation := range reservations {
			if reservation.Session == scratchWitnessSession {
				bootHolders = append(bootHolders, reservation.Principal)
			}
		}
		t.Logf("reservations (boot.Load, every identity provider, %d names reserved) of %s: %v", len(reservations), scratchWitnessSession, bootHolders)
		if !slices.Equal(bootHolders, []string{kubernetes.Principal(scratchWitnessAccount)}) {
			t.Errorf("boot reservations of %s = %v, want the witness alone", scratchWitnessSession, bootHolders)
		}
		bootMentions := settings.Mentions(identity.Account{Kind: kubernetes.Kind, Address: scratchWitnessAccount})
		t.Logf("boot mentions of %s: %+v", scratchWitnessAccount, bootMentions)
	}

	var naming []string
	for _, key := range slices.Sorted(maps.Keys(r.env)) {
		if n := strings.Count(r.env[key], scratchWitnessSession); n > 0 {
			naming = append(naming, key+"×"+strconv.Itoa(n))
		}
	}
	t.Logf("rendered settings whose value holds %q: %v", scratchWitnessSession, naming)
	if !slices.Equal(naming, []string{"BROKER_EXCHANGE_READ_ACCOUNTS×1"}) {
		t.Errorf("settings naming %s = %v, want BROKER_EXCHANGE_READ_ACCOUNTS once", scratchWitnessSession, naming)
	}
	var accountNaming []string
	for _, key := range slices.Sorted(maps.Keys(r.env)) {
		if strings.Contains(r.env[key], scratchWitnessAccount) {
			accountNaming = append(accountNaming, key)
		}
	}
	t.Logf("rendered settings whose value names %s: %v", scratchWitnessAccount, accountNaming)
	if !slices.Equal(accountNaming, []string{"BROKER_EXCHANGE_READ_ACCOUNTS"}) {
		t.Errorf("settings naming %s = %v, want BROKER_EXCHANGE_READ_ACCOUNTS alone", scratchWitnessAccount, accountNaming)
	}
}

func TestScratchWitnessWrongAudienceIsRefused(t *testing.T) {
	r := scratchWitnessLoad(t)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "staging-stand-in-key")
	env := maps.Clone(r.env)
	env["BROKER_K8S_OIDC_ISSUER"] = scratchWitnessIssuer + "=" + issuer.URL()
	cfg, err := kubernetes.LoadConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("kubernetes.LoadConfig with a stand-in issuer under the name %s: %v", scratchWitnessIssuer, err)
	}
	cfg.WaitArm = testwait.BoundArm(t)
	p, err := kubernetes.New(cfg)
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	audiences := cfg.PodAudiences()
	t.Logf("stand-in issuer under the rendered name %s; rendered audiences: BROKER_K8S_OIDC_AUDIENCE=%v BROKER_EXCHANGE_K8S_AUDIENCE=%q -> PodAudiences=%v", scratchWitnessIssuer, cfg.Audiences, cfg.ExchangeAudience, audiences)
	tt := p.TokenTypes()
	if len(tt) != 1 || tt[0].Audience != "legion-broker-exchange" || tt[0].Issuer != issuer.URL() {
		t.Errorf("TokenTypes = %+v, want one type of audience legion-broker-exchange from the stand-in issuer", tt)
	}
	mint := func(audience string) string {
		claims := maps.Clone(issuer.Claims(scratchWitnessAccount, audience))
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": scratchWitnessPodUID}}
		return issuer.Mint(t, key, claims)
	}
	verifier := p.PodVerifier(audiences)
	ctx := context.Background()
	claims, err := verifier.Verify(ctx, mint("legion-broker-exchange"))
	t.Logf("audience: a witness token of audience legion-broker-exchange -> subject=%s pod=%s, err=%v", claims.Subject, claims.PodUID, err)
	if err != nil || claims.Subject != scratchWitnessAccount || claims.PodUID != scratchWitnessPodUID {
		t.Errorf("Verify(the exchange audience) = %+v, %v; want the witness and its pod", claims, err)
	}
	for _, audience := range []string{"envoy-nats", "legion-broker-pod-registration", "dispatch-stg", "legion-broker-exchange-other", "https://dispatch.staging.theorem.dev"} {
		_, err := verifier.Verify(ctx, mint(audience))
		t.Logf("audience: a witness token of audience %q -> err=%v", audience, err)
		if !errors.Is(err, oidc.ErrAudience) {
			t.Errorf("Verify(audience %q) = %v, want oidc.ErrAudience", audience, err)
		}
	}
	exchangeOnly := p.PodVerifier([]string{cfg.ExchangeAudience})
	_, err = exchangeOnly.Verify(ctx, mint("agent-secrets"))
	t.Logf("audience: at the exchange audience alone, a witness token of audience agent-secrets -> err=%v", err)
	if !errors.Is(err, oidc.ErrAudience) {
		t.Errorf("Verify(agent-secrets at the exchange audience alone) = %v, want oidc.ErrAudience", err)
	}
}
