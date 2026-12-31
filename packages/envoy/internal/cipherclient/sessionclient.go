package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/googleidentity"
)

// ErrNoBrokerRoute is that the environment names no broker trade: no AGENT_SECRETS_URL, or no
// identity this machine proves. The error that wraps it says which.
var ErrNoBrokerRoute = errors.New("no broker trade")

// ReadTrade narrows a trade to the scope read, at the cut AsOf where it is set.
type ReadTrade struct {
	AsOf string
}

// SessionClientOptions configures the HTTP client and diagnostics used for a session's trade.
type SessionClientOptions struct {
	HTTP      *http.Client
	UserAgent string
	Log       *slog.Logger
}

// SessionClient is the client of one session's broker trade. Session is the name the trade
// names, "" for none. TokenFile is that the token is read from CIPHER_TOKEN_FILE and never traded.
type SessionClient struct {
	Client          *Client
	Session         string
	TokenFile       bool
	cachePrincipal  string
	deviceKey       string
	keyFromIdentity bool
	person          string
	selection       string
}

// BrokerRoute reads only the environment and reports which route it selects: nil where it
// selects a broker trade or the token-file identity, an error wrapping ErrNoBrokerRoute where it
// names none, and another error where the selected identity lacks a setting it requires.
// Address errors are reported at credential construction or first use.
func BrokerRoute(getenv func(string) string) error {
	if strings.TrimSpace(getenv(IdentityVar)) == IdentityTokenFile {
		return nil
	}
	var address brokerAddressError
	if _, err := sessionMachine(getenv, nil); err != nil && !errors.As(err, &address) {
		return err
	}
	return nil
}

func sessionMachine(getenv func(string) string, client *http.Client) (Source, error) {
	if strings.TrimSpace(getenv(BrokerURLVar)) == "" {
		return nil, fmt.Errorf("%w: %s names no secrets broker to trade it at", ErrNoBrokerRoute, BrokerURLVar)
	}
	machine, err := machineIdentity(getenv, client)
	if err != nil {
		return nil, err
	}
	if machine == nil {
		return nil, fmt.Errorf("%w: %s names no identity this machine proves", ErrNoBrokerRoute, IdentityVar)
	}
	return machine, nil
}

// NewSessionClient makes the client that trades for the session own ("" for the environment's
// rules), narrowed to reading where read is not nil.
func NewSessionClient(ctx context.Context, getenv func(string) string, own string, read *ReadTrade, opts SessionClientOptions) (*SessionClient, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(getenv(IdentityVar)) == IdentityTokenFile {
		return sessionTokenFileClient(getenv, own, read)
	}
	httpClient := opts.HTTP
	if httpClient == nil {
		httpClient = HTTPClient()
	}
	machine, err := sessionMachine(getenv, httpClient)
	if err != nil {
		return nil, err
	}
	raw := WithoutTrailingSlashes(strings.TrimSpace(getenv(BrokerURLVar)))
	if !isSessionHTTPURL(raw) {
		return nil, fmt.Errorf("%s is not an http or https URL", BrokerURLVar)
	}
	if err := cipheraddr.New(raw).RefuseProxiedLocalhost(BrokerURLVar); err != nil {
		return nil, err
	}
	cfg := Config{
		BrokerURL: cipheraddr.New(raw), Subject: machine, Session: TradeSession(getenv, own),
		HTTP: httpClient, UserAgent: opts.UserAgent, Log: opts.Log,
	}
	if read != nil {
		cfg.Scope, cfg.AsOf = oauthwire.ScopeRead, read.AsOf
	}
	if login, ok := machine.(*DeviceLoginIdentity); ok {
		return sessionDeviceClient(ctx, getenv, cfg, login)
	}
	boxKey, err := enrolledBoxKey(ctx, getenv)
	if err != nil {
		return nil, err
	}
	record, err := signInForTrade(getenv)
	if err != nil {
		return nil, err
	}
	if record != nil {
		flow, err := sessionSignInFlow(ctx, getenv, cfg, *record)
		if err != nil {
			return nil, err
		}
		if flow != nil {
			cfg.Key, err = signInTradeKey(*record)
			if err != nil {
				return nil, err
			}
			cfg.Subject = &PersonIdentity{Flow: flow, RefreshToken: record.RefreshToken, Person: signInPersonName(record.Person)}
			cfg.Actor, cfg.Session = machine, strings.TrimSpace(own)
			if cfg.Session == "" {
				cfg.Session = SessionFor(*record)
			}
			client, err := sessionExchange(getenv, cfg, true)
			if err != nil {
				return nil, err
			}
			client.keyFromIdentity, client.person = true, record.Person
			return client, nil
		}
	}
	cfg.Key, cfg.NoLauncherCredential = boxKey, true
	if cfg.Key == nil {
		cfg.Key, err = MachineKey(getenv)
		if err != nil {
			return nil, err
		}
	}
	client, err := sessionExchange(getenv, cfg, false)
	if err != nil {
		return nil, err
	}
	kind := strings.TrimSpace(getenv(IdentityVar))
	client.keyFromIdentity = boxKey != nil || (kind == IdentityKubernetes || kind == IdentityPane) && strings.TrimSpace(getenv(KeyDirVar)) != ""
	return client, nil
}

func (s *SessionClient) bindPrincipal(ctx context.Context) error {
	if s.TokenFile || s.cachePrincipal != "" {
		return nil
	}
	client := s.Client
	source := &client.subject
	parts := []string{"machine", client.projects}
	if client.actor != nil {
		person, ok := client.subject.(*PersonIdentity)
		if !ok {
			return errors.New("the sign-in source does not define a session principal")
		}
		source = &client.actor
		parts = []string{"sign-in", s.person, person.Flow.Issuer, person.Flow.ClientID, client.projects}
	}
	var key string
	if s.keyFromIdentity {
		var err error
		key, err = proof.Thumbprint(&client.key.PublicKey)
		if err != nil {
			return err
		}
	}
	parts = append(parts, key)
	if selection := sessionSourceSelection(*source); selection != nil {
		s.selection = sessionPrincipalDigest(append(parts, selection...)...)
	}
	resolved, identity, err := resolveSessionSource(ctx, *source)
	if err != nil {
		return err
	}
	*source = resolved
	s.cachePrincipal = sessionPrincipalDigest(append(parts, identity...)...)
	return nil
}

func sessionPrincipalDigest(parts ...string) string {
	data, _ := json.Marshal(parts)
	return sessionDigest(string(data))
}

func sessionSourceSelection(source Source) []string {
	switch current := source.(type) {
	case *MetadataIdentity:
		return []string{IdentityMetadata, current.environment()(googleidentity.MetadataHostVar), current.Audience, strconv.FormatBool(current.FromBroker)}
	case *PoolIdentity:
		subject := sessionSourceSelection(current.Subject)
		if subject == nil {
			return nil
		}
		return append([]string{IdentityPool, current.Audience, current.ServiceAccount, current.TokenAudience,
			current.SecurityTokenServiceURL, current.IAMCredentialsURL}, subject...)
	default:
		return nil
	}
}

type resolvedSessionSource struct {
	Source
	token string
	kind  string
}

func (s resolvedSessionSource) Token(context.Context) (string, string, error) {
	return s.token, s.kind, nil
}

type sessionMetadataSource struct {
	*MetadataIdentity
	account string
}

func (s sessionMetadataSource) Token(ctx context.Context) (string, string, error) {
	token, kind, err := s.MetadataIdentity.Token(ctx)
	if err != nil {
		return "", "", err
	}
	payload := sessionJWTPayload(token)
	var claims map[string]json.RawMessage
	var account string
	if !uniqueJSON(payload) || json.Unmarshal(payload, &claims) != nil ||
		json.Unmarshal(claims["email"], &account) != nil || account != s.account {
		return "", "", errors.New("the metadata identity token does not match the default metadata service account")
	}
	return token, kind, nil
}

func resolveSessionSource(ctx context.Context, source Source) (Source, []string, error) {
	switch current := source.(type) {
	case *ProjectedToken:
		return resolveSessionAssertion(ctx, current, IdentityKubernetes)
	case *WorkflowRunTokenFile:
		return resolveSessionAssertion(ctx, current, "github-actions-file")
	case *PaneIdentity:
		return resolveSessionAssertion(ctx, current, IdentityPane)
	case *GitHubActionsIdentity:
		return current, []string{IdentityGitHubActions, current.RequestURL, current.Audience, sessionDigest(current.RequestToken)}, nil
	case *MetadataIdentity:
		getenv := current.environment()
		account, err := googleidentity.ProbeWithEnv(ctx, getenv)
		if err != nil {
			return nil, nil, fmt.Errorf("read the default metadata service account: %w", err)
		}
		return sessionMetadataSource{MetadataIdentity: current, account: account},
			[]string{IdentityMetadata, getenv(googleidentity.MetadataHostVar), account, current.Audience}, nil
	case *PoolIdentity:
		resolved, subject, err := resolveSessionSource(ctx, current.Subject)
		if err != nil {
			return nil, nil, err
		}
		pool := *current
		pool.Subject = resolved
		return &pool, append([]string{IdentityPool, current.Audience, current.ServiceAccount, current.TokenAudience,
			current.SecurityTokenServiceURL, current.IAMCredentialsURL}, subject...), nil
	default:
		return nil, nil, errors.New("the selected identity does not define a session principal")
	}
}

func resolveSessionAssertion(ctx context.Context, source Source, route string) (Source, []string, error) {
	raw, kind, err := source.Token(ctx)
	if err != nil {
		return nil, nil, err
	}
	return resolvedSessionSource{Source: source, token: raw, kind: kind}, []string{route, sessionDigest(raw)}, nil
}

func isSessionHTTPURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Hostname() != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

func sessionTokenFileClient(getenv func(string) string, own string, read *ReadTrade) (*SessionClient, error) {
	if _, err := required(getenv, TokenFileVar, IdentityTokenFile); err != nil {
		return nil, err
	}
	session, err := required(getenv, SessionVar, IdentityTokenFile)
	if err != nil {
		return nil, err
	}
	if own := strings.TrimSpace(own); own != "" && own != session {
		return nil, fmt.Errorf("token file %s cannot serve a different session", TokenFileVar)
	}
	asOf := ""
	if read != nil {
		asOf = read.AsOf
	}
	client, err := NewTokenFileClient(getenv, read != nil, asOf)
	if err != nil {
		return nil, err
	}
	return &SessionClient{Client: client, Session: session, TokenFile: true}, nil
}

func requireDevicePersonTrade(getenv func(string) string) error {
	off, err := personTradeOff(getenv)
	if err != nil {
		return err
	}
	if off {
		return fmt.Errorf("%s=off turns off every trade made as a person, and %s=%s trades this machine's device login as the person who approved it; unset one of them",
			personTradeVar, IdentityVar, IdentityDeviceLogin)
	}
	return nil
}

func sessionDeviceClient(ctx context.Context, getenv func(string) string, cfg Config, login *DeviceLoginIdentity) (*SessionClient, error) {
	if err := requireDevicePersonTrade(getenv); err != nil {
		return nil, err
	}
	binding, err := login.loaded(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkDeviceLoginBroker(binding.broker, cfg.BrokerURL.Raw(), binding.scopes); err != nil {
		return nil, err
	}
	cfg.Key = binding.key
	if cfg.Session == "" {
		cfg.Session = DeviceLoginSessionName(binding.thumbprint)
	}
	session, err := sessionExchange(getenv, cfg, true)
	if err != nil {
		return nil, err
	}
	session.deviceKey = binding.thumbprint
	session.cachePrincipal = sessionPrincipalDigest(IdentityDeviceLogin, binding.broker, binding.credentialID, binding.thumbprint, session.Client.projects)
	return session, nil
}

func sessionExchange(getenv func(string) string, cfg Config, person bool) (*SessionClient, error) {
	if person {
		var err error
		cfg.Projects, err = TradeProjects(getenv)
		if err != nil {
			return nil, err
		}
		if cfg.Scope == oauthwire.ScopeRead {
			cfg.HolderKey, err = proof.NewKey()
			if err != nil {
				return nil, err
			}
		}
	}
	client, err := New(cfg)
	if err != nil {
		return nil, err
	}
	return &SessionClient{Client: client, Session: cfg.Session}, nil
}
