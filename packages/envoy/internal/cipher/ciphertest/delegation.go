package ciphertest

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	DelegationProject            = "ACME"
	DelegationPerson             = "agent@example.com"
	DelegationDaemonPerson       = "daemon@example.com"
	DelegationDaemonAccount      = "system:serviceaccount:acme:daemon"
	DelegationDaemonSession      = "legion-daemon:ACME"
	DelegationAccount            = "system:serviceaccount:acme:agent"
	DelegationServiceAccount     = "system:serviceaccount:acme:job"
	DelegationOtherAccount       = "system:serviceaccount:other:agent"
	DelegationOtherDaemonAccount = "system:serviceaccount:other:daemon"
	DelegationOtherDaemonSession = "legion-daemon:OTHER"
	DelegationReservedAccount    = "system:serviceaccount:other:reserved"
	DelegationReservedSession    = "other-reserved-agent"

	DelegationAccounts = ExchangeAccount + "=" + ExchangeProject + "=" + ExchangePerson + "=" + ExchangeSession +
		" " + ExchangeRolesAccount + "=" + ExchangeProject + "=" + ExchangePerson +
		" " + DaemonExchangeAccount + "=" + ExchangeProject + "=" + ExchangePerson + "=" + DaemonExchangeSession +
		" " + OtherProjectAccount + "=" + OtherProject + "=" + ExchangePerson + "=" + OtherProjectSession +
		" " + DelegationDaemonAccount + "=ACME=" + DelegationDaemonPerson + "=" + DelegationDaemonSession +
		" " + DelegationAccount + "=ACME=" + DelegationPerson +
		" " + DelegationOtherAccount + "=OTHER=" + DelegationPerson +
		" " + DelegationOtherDaemonAccount + "=OTHER=" + DelegationDaemonPerson + "=" + DelegationOtherDaemonSession +
		" " + DelegationReservedAccount + "=OTHER=" + DelegationPerson + "=" + DelegationReservedSession
)

func WithDelegationAccounts() Option {
	return func(c *rigConfig) {
		c.exchangeAccounts = DelegationAccounts
		c.exchangeJobAccounts = DelegationServiceAccount + "=ACME"
		c.podRegistrars = api.PodRegistrars{}
		for _, registrar := range []string{DelegationDaemonAccount, DelegationOtherDaemonAccount} {
			for _, account := range []string{DelegationAccount, DelegationServiceAccount, DelegationOtherAccount} {
				c.podRegistrars[api.PodRegistrar{Registrar: registrar, Pod: account}] = struct{}{}
			}
		}
	}
}

type DelegationClient struct {
	Key         *ecdsa.PrivateKey
	AccessToken string
}

type DelegationSubject struct {
	Session, Account, PodUID, Registrar string
	Project, Person, Service            string
	Key                                 *ecdsa.PrivateKey
	Generation                          int64
	// SecondCluster registers the pod with a token of WithSecondPodIssuer's second cluster.
	SecondCluster bool
}

type TokenResponse struct {
	Status       int    `json:"-"`
	Body         []byte `json:"-"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
}

type DelegationRig struct {
	Broker   *Rig
	Daemon   DelegationClient
	Subject  DelegationSubject
	Response TokenResponse
}

func NewDelegationRig(t *testing.T, opts ...Option) *DelegationRig {
	t.Helper()
	r := NewRig(t, append([]Option{WithDelegationAccounts()}, opts...)...)
	f := &DelegationRig{Broker: r}
	f.Daemon = r.DelegationDaemon(t, DelegationDaemonAccount)
	f.Subject = f.RegisterSubject(t, "acme-agent", DelegationAccount)
	// Callers must see the real refusal on a broker that predates this grant.
	f.Response = f.Trade(t, f.Subject.Session)
	return f
}

func (r *Rig) DelegationDaemon(t *testing.T, account string) DelegationClient {
	t.Helper()
	key := NewSigningKey(t)
	answer := TokenForm(t, r.URL, key, PodExchangeForm(r.MintSubjectToken(t, account, uuid.NewString()), ""))
	if answer.Status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("daemon's ordinary pod exchange = %d %s, want an access token", answer.Status, answer.Body)
	}
	return DelegationClient{Key: key, AccessToken: answer.AccessToken}
}

func (f *DelegationRig) RegisterSubject(t *testing.T, session, account string) DelegationSubject {
	t.Helper()
	subject := DelegationSubject{
		Session: session, Account: account, PodUID: uuid.NewString(), Registrar: DelegationDaemonAccount,
		Key: NewSigningKey(t), Generation: 2, Project: DelegationProject, Person: DelegationPerson,
	}
	if account == DelegationServiceAccount {
		subject.Person, subject.Service = "", account
	}
	if account == DelegationOtherAccount {
		subject.Project = "OTHER"
	}
	status, body := f.Broker.RegisterDelegationSubject(t, subject)
	if status != http.StatusOK {
		t.Fatalf("registering %s = %d %s, want 200", session, status, body)
	}
	return subject
}

func (r *Rig) RegisterDelegationSubject(t *testing.T, subject DelegationSubject) (int, []byte) {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&subject.Key.PublicKey)
	if err != nil {
		t.Fatalf("subject key thumbprint: %v", err)
	}
	podToken := r.MintAccountPodToken(t, subject.Account, subject.PodUID, time.Hour)
	if subject.SecondCluster {
		podToken = r.SecondAccountPodToken(t, subject.Account, subject.PodUID, time.Hour)
	}
	return r.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + r.MintAccountToken(t, subject.Registrar, time.Hour)},
		map[string]any{
			"pod_token": podToken,
			"session":   subject.Session, "thumbprint": thumbprint, "generation": subject.Generation,
		})
}

func PodExchangeForm(token, session string) url.Values {
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {token}, "subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
	}
	if session != "" {
		form.Set("session", session)
	}
	return form
}

func DelegationForm(subject, actor string) url.Values {
	return url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {subject}, "subject_token_type": {"urn:envoy:params:oauth:token-type:registered-session"},
		"actor_token": {actor}, "actor_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
	}
}

func (f *DelegationRig) Trade(t *testing.T, session string) TokenResponse {
	t.Helper()
	return TokenForm(t, f.Broker.URL, f.Daemon.Key, DelegationForm(session, f.Daemon.AccessToken))
}

func TokenForm(t *testing.T, baseURL string, key *ecdsa.PrivateKey, form url.Values) TokenResponse {
	t.Helper()
	answer, err := PostTokenForm(testwait.Context(t), baseURL, key, form)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// PostTokenForm is TokenForm answering its failure rather than failing a test, for a goroutine
// other than the test's own.
func PostTokenForm(ctx context.Context, baseURL string, key *ecdsa.PrivateKey, form url.Values) (TokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return TokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if key != nil {
		compact, err := dpopproof.Sign(key, http.MethodPost, req.URL.String(), "", "")
		if err != nil {
			return TokenResponse{}, err
		}
		req.Header.Set("DPoP", compact)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return TokenResponse{}, fmt.Errorf("POST /v1/oauth/token: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return TokenResponse{}, err
	}
	var answer TokenResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		return TokenResponse{}, fmt.Errorf("token answer = %d %s: %w", resp.StatusCode, body, err)
	}
	answer.Status, answer.Body = resp.StatusCode, body
	return answer, nil
}

func (r *Rig) RawIntrospect(t *testing.T, token string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, r.URL+"/v1/oauth/introspect", strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+r.ListenerToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated introspection = %d %s: %v", resp.StatusCode, body, err)
	}
	return body
}

func (r *Rig) DelegationReplica(t *testing.T, accounts string) string {
	t.Helper()
	identities := newIdentities(t, r.podIssuer, nil, r.secondIssuer, testwait.BoundArm(t), "", map[string]string{
		"BROKER_EXCHANGE_ACCOUNTS": accounts, "BROKER_EXCHANGE_JOB_ACCOUNTS": DelegationServiceAccount + "=ACME",
	}).Registry
	options := append(slices.Clone(r.providerOptions), func(c *providerConfig) { c.identities = identities })
	provider := NewOAuthProvider(t, r.Store, r.podIssuer, options...)
	logins := *r.deps.MachineLogin
	logins.OAuth = provider
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	deps := r.deps
	deps.PublicURL = srv.URL
	deps.OAuth, deps.MachineLogin, deps.DeviceLogin, deps.TokenHooks = provider, &logins, logins.LoginDevice, logins.TokenHooks()
	api.Register(mux, deps)
	return srv.URL
}
