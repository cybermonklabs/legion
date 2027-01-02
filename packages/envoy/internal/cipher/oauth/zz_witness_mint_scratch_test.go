package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/testpool"
)

const (
	scratchWitnessAccount      = "system:serviceaccount:agent-sessions:staging-check-witness"
	scratchWitnessService      = "staging-check-witness"
	scratchWitnessSession      = "staging-check-witness-legion-delivery"
	scratchWitnessPodUID       = "5e1f0c3a-7b2d-4c8e-9a61-0d2f4b7c8e90"
	scratchWitnessIssuerName   = "dispatch-stg"
	scratchAgentSessionAccount = "system:serviceaccount:agent-sessions:agent-session"
	scratchReaderAccount       = "system:serviceaccount:agent-sessions:staging-check-reader"
)

type scratchWitnessBroker struct {
	provider *Provider
	registry *identity.Registry
	cfg      kubernetes.Config
	iss      string
}

func scratchWitnessBrokerOf(t *testing.T) scratchWitnessBroker {
	t.Helper()
	var env map[string]string
	if err := json.Unmarshal([]byte(scratchWitnessStagingBrokerEnvJSON), &env); err != nil {
		t.Fatalf("the embedded staging broker environment: %v", err)
	}
	t.Logf("env: %d variables, source file sha256 %s", len(env), scratchWitnessEnvSHA256)
	cfg, err := kubernetes.LoadConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("kubernetes.LoadConfig: %v", err)
	}
	pods, err := kubernetes.New(cfg)
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry: %v", err)
	}
	var iss string
	for _, issuer := range cfg.ExchangeIssuers {
		if issuer.Name == scratchWitnessIssuerName {
			iss = issuer.URL
		}
	}
	return scratchWitnessBroker{provider: &Provider{exchange: ExchangeConfig{Registry: registry}}, registry: registry, cfg: cfg, iss: iss}
}

type scratchWitnessDecision struct {
	principal string
	session   *oauthstore.ExchangeSession
	granted   oauth2.Arguments
	err       error
}

func (b scratchWitnessBroker) decide(account, audience, iss, session string, narrowed bool) scratchWitnessDecision {
	request := &oauth2.Request{
		Form: url.Values{
			FormSubjectTokenType:  {oauthwire.SubjectTokenTypeKubernetes},
			oauthwire.FormSession: {session},
		},
		Session: oauthstore.NewExchangeSession(),
	}
	if narrowed {
		request.RequestedScope = oauth2.Arguments{oauthwire.ScopeRead}
	}
	token := map[string]any{
		"sub":           account,
		"aud":           audience,
		"iss":           iss,
		"kubernetes.io": map[string]any{"pod": map[string]any{"uid": scratchWitnessPodUID}},
	}
	principal, err := b.provider.decide(context.Background(), request, token, oauthwire.Claims{})
	return scratchWitnessDecision{principal: principal, session: request.Session.(*oauthstore.ExchangeSession), granted: request.GetGrantedScopes(), err: err}
}

func scratchHint(err error) string {
	if err == nil {
		return ""
	}
	return oauth2.ErrorToRFC6749Error(err).HintField
}

func TestScratchWitnessMintIsReadOnlyWithNoProject(t *testing.T) {
	b := scratchWitnessBrokerOf(t)
	for _, c := range []struct {
		name, session string
		narrowed      bool
		wantScope     string
	}{
		{"the witness naming its session", scratchWitnessSession, false, oauthwire.ProjectScopeNone},
		{"the witness naming no session", "", false, oauthwire.ProjectScopeNone},
		{"the witness naming its session and asking for the scope read", scratchWitnessSession, true, oauthwire.ProjectScopeReadNone},
	} {
		d := b.decide(scratchWitnessAccount, b.cfg.ExchangeAudience, b.iss, c.session, c.narrowed)
		decided := d.session.Decided
		t.Logf("mint: %s -> principal=%s session=%q service=%q person=%q project_scope=%q projects=%v granted_scopes=%v instance=%q issue_create=%t err=%v",
			c.name, d.principal, decided.Session, decided.Service, decided.Person, decided.ProjectScope, decided.Projects, []string(d.granted), d.session.Instance, d.session.IssueCreateEligible, d.err)
		if d.err != nil {
			t.Errorf("%s: decide refused: %v (%s)", c.name, d.err, scratchHint(d.err))
			continue
		}
		if d.principal != kubernetes.Principal(scratchWitnessAccount) || decided.Session != scratchWitnessSession || decided.Service != scratchWitnessService ||
			decided.Person != "" || decided.ProjectScope != c.wantScope || len(decided.Projects) != 0 || decided.PersonPod || d.session.Instance != "" || d.session.IssueCreateEligible {
			t.Errorf("%s: decided %+v for %s, want session %s, service %s, no person, project scope %s, no project", c.name, decided, d.principal, scratchWitnessSession, scratchWitnessService, c.wantScope)
		}
		if !slices.Equal([]string(d.granted), []string{oauthwire.ScopeRead}) {
			t.Errorf("%s: granted scopes %v, want [read] alone", c.name, d.granted)
		}
	}
}

func TestScratchWitnessMintRefusesOtherAudiencesAndAccounts(t *testing.T) {
	b := scratchWitnessBrokerOf(t)
	tt, _, _ := b.registry.TokenType(kubernetes.SubjectTokenType)
	t.Logf("exchange token type %s: audience %q, issuer %s", tt.Name, tt.Audience, tt.Issuer)
	for _, audience := range []string{"agent-secrets", "envoy-nats", "legion-broker-pod-registration", ""} {
		d := b.decide(scratchWitnessAccount, audience, b.iss, scratchWitnessSession, false)
		t.Logf("mint audience: a witness token of audience %q -> err=%v hint=%q decided_session=%q", audience, d.err, scratchHint(d.err), d.session.Decided.Session)
		if !errors.Is(d.err, oauth2.ErrInvalidRequest) || !strings.Contains(scratchHint(d.err), "not minted for legion-broker-exchange") || d.session.Decided.Session != "" {
			t.Errorf("audience %q: %v (%s), want invalid_request naming legion-broker-exchange and nothing decided", audience, d.err, scratchHint(d.err))
		}
	}
	for _, c := range []struct {
		name, account string
		want          error
	}{
		{"staging-check-reader naming the witness session", scratchReaderAccount, exchange.ErrSessionMismatch},
		{"an unlisted account of the witness namespace", "system:serviceaccount:agent-sessions:staging-check-witness-two", exchange.ErrNoEntry},
	} {
		d := b.decide(c.account, b.cfg.ExchangeAudience, b.iss, scratchWitnessSession, false)
		t.Logf("mint refuse: %s -> err=%v hint=%q", c.name, d.err, scratchHint(d.err))
		if !errors.Is(d.err, oauth2.ErrInvalidRequest) || !errors.Is(d.err, c.want) {
			t.Errorf("%s: %v, want invalid_request wrapping %v", c.name, d.err, c.want)
		}
	}
}

func TestScratchWitnessReservationHoldsTheNameInTheTokenStore(t *testing.T) {
	b := scratchWitnessBrokerOf(t)
	ctx := context.Background()
	pool, err := testpool.NewPool(ctx, storetest.URL(t))
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	store := oauthstore.New(pool)
	reservations := map[string]string{}
	for _, reservation := range b.registry.Policy().Reservations() {
		reservations[reservation.Session] = reservation.Principal
	}
	store.Reserved = reservations
	t.Logf("reservation: %s is reserved for %q (%d names reserved by the rendered Kubernetes settings)", scratchWitnessSession, reservations[scratchWitnessSession], len(reservations))
	left, err := store.ReserveSessions(ctx, reservations)
	if err != nil || len(left) != 0 {
		t.Fatalf("ReserveSessions = %v, %v; want every name reserved", left, err)
	}
	hour := time.Now().Add(time.Hour)
	witness := kubernetes.Principal(scratchWitnessAccount)
	for _, c := range []struct {
		name, principal string
		want            error
	}{
		{"the agent-session account, whose entry fixes no session", kubernetes.Principal(scratchAgentSessionAccount), oauthstore.ErrSessionHeld},
		{"staging-check-reader", kubernetes.Principal(scratchReaderAccount), oauthstore.ErrSessionHeld},
		{"a person", exchange.PersonPrincipal("sami@theorem.dev"), oauthstore.ErrSessionHeld},
		{"the witness", witness, nil},
		{"the agent-session account after the witness claimed it", kubernetes.Principal(scratchAgentSessionAccount), oauthstore.ErrSessionHeld},
	} {
		fixed := reservations[scratchWitnessSession] == c.principal
		take, err := store.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: scratchWitnessSession, Principal: c.principal, Fixed: fixed, Expires: hour})
		t.Logf("reservation: %s (fixed %t) claims %s -> take=%+v err=%v", c.name, fixed, scratchWitnessSession, take, err)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: BindExchangeSession = %v, want %v", c.name, err, c.want)
		}
	}
}
