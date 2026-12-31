package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redact"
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
	launcherKey     *ecdsa.PrivateKey
	launcherPending bool
}

// BrokerRoute reads only the environment and reports which route it selects: nil where it
// selects a broker trade or the token-file identity, an error wrapping ErrNoBrokerRoute where it
// names none, and another error where the selected identity lacks a setting it requires. It
// opens no file and checks no URL, so nil does not mean a trade can be made: NewSessionClient
// makes those checks.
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

var sessionBrokerVariables = [...]string{
	BrokerURLVar,
	IdentityVar,
	TokenFileVar,
	MachineTokenFileVar,
	KeyDirVar,
	PaneRegistrarVar,
	EnrollWaitVar,
	MachineAudienceVar,
	googleidentity.MetadataHostVar,
	SessionVar,
	ProjectsVar,
	PoolAudienceVar,
	PoolAccountVar,
	ActionsIDTokenRequestURLVar,
	ActionsIDTokenRequestTokenVar,
	DeviceLoginFileVar,
	SignInDirVar,
	"XDG_STATE_HOME",
	"HOME",
	PersonVar,
	personTradeVar,
	SignInIssuerVar,
	SignInClientIDVar,
	SignInClientSecretFileVar,
}

type sessionClientBuild struct {
	forCache             bool
	endedEnrollments     map[enrollmentIdentity]struct{}
	allowPendingLauncher bool
	lastLauncherKey      *ecdsa.PrivateKey
}

// NewSessionClient makes the client that trades for the session own ("" for the environment's
// rules), narrowed to reading where read is not nil.
func NewSessionClient(ctx context.Context, getenv func(string) string, own string, read *ReadTrade, opts SessionClientOptions) (*SessionClient, error) {
	return newSessionClient(ctx, getenv, own, read, opts, sessionClientBuild{})
}

func newSessionClient(ctx context.Context, getenv func(string) string, own string, read *ReadTrade, opts SessionClientOptions, build sessionClientBuild) (*SessionClient, error) {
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
		client, err := sessionDeviceClient(getenv, cfg, login)
		if err != nil || !build.forCache {
			return client, err
		}
		client.deviceKey, err = login.Thumbprint()
		if err != nil {
			return nil, err
		}
		return bindSessionPrincipal(ctx, getenv, client, "device-login", "", client.deviceKey)
	}
	boxKey, pending, err := enrolledBoxKey(ctx, getenv, build.allowPendingLauncher)
	if err != nil {
		return nil, err
	}
	if pending && boxKey == nil {
		boxKey = build.lastLauncherKey
	}
	record, err := signInForTrade(getenv)
	if err != nil {
		return nil, err
	}
	if record != nil {
		flow, err := sessionSignInFlow(ctx, getenv, cfg, *record, build.endedEnrollments)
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
			if err != nil || !build.forCache {
				return client, err
			}
			thumbprint, err := proof.Thumbprint(&cfg.Key.PublicKey)
			if err != nil {
				return nil, err
			}
			client.launcherKey, client.launcherPending = boxKey, pending
			return bindSessionPrincipal(ctx, getenv, client, "sign-in", record.Person, thumbprint)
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
	if err != nil || !build.forCache {
		return client, err
	}
	var thumbprint string
	kind := strings.TrimSpace(getenv(IdentityVar))
	if boxKey != nil || (kind == IdentityKubernetes || kind == IdentityPane) && strings.TrimSpace(getenv(KeyDirVar)) != "" {
		thumbprint, err = proof.Thumbprint(&cfg.Key.PublicKey)
		if err != nil {
			return nil, err
		}
	}
	client.launcherKey, client.launcherPending = boxKey, pending
	return bindSessionPrincipal(ctx, getenv, client, "machine", "", thumbprint)
}

func bindSessionPrincipal(ctx context.Context, getenv func(string) string, session *SessionClient, route, person, thumbprint string) (*SessionClient, error) {
	source := &session.Client.subject
	if session.Client.actor != nil {
		source = &session.Client.actor
	}
	resolved, identity, err := resolveSessionSource(ctx, *source)
	if err != nil {
		return nil, err
	}
	*source = resolved

	values := []string{route, person, thumbprint, identity}
	for _, name := range sessionBrokerVariables {
		values = append(values, getenv(name))
	}
	if personSource, ok := session.Client.subject.(*PersonIdentity); ok {
		values = append(values, personSource.Flow.Issuer, personSource.Flow.ClientID)
	}
	data, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	session.cachePrincipal = sessionDigest(string(data))
	return session, nil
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

func resolveSessionSource(ctx context.Context, source Source) (Source, string, error) {
	switch current := source.(type) {
	case *MetadataIdentity:
		account, err := googleidentity.Probe(ctx)
		if err != nil {
			return nil, "", fmt.Errorf("read the default metadata service account: %w", err)
		}
		return sessionMetadataSource{MetadataIdentity: current, account: account}, account, nil
	case *PoolIdentity:
		resolved, identity, err := resolveSessionSource(ctx, current.Subject)
		if err != nil {
			return nil, "", err
		}
		pool := *current
		pool.Subject = resolved
		return &pool, identity, nil
	case *ProjectedToken, *WorkflowRunTokenFile, *PaneIdentity:
		raw, kind, err := source.Token(ctx)
		if err != nil {
			if _, file := source.(*WorkflowRunTokenFile); file {
				return nil, "", fmt.Errorf("read the workflow run's token file: %w", redact.File(err))
			}
			return nil, "", err
		}
		return resolvedSessionSource{Source: source, token: raw, kind: kind}, sessionDigest(raw), nil
	default:
		return source, "", nil
	}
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

func sessionDeviceClient(getenv func(string) string, cfg Config, login *DeviceLoginIdentity) (*SessionClient, error) {
	if err := requireDevicePersonTrade(getenv); err != nil {
		return nil, err
	}
	key, err := login.Key()
	if err != nil {
		return nil, err
	}
	cfg.Key = key
	if cfg.Session == "" {
		thumbprint, err := login.Thumbprint()
		if err != nil {
			return nil, err
		}
		cfg.Session = DeviceLoginSessionName(thumbprint)
	}
	return sessionExchange(getenv, cfg, true)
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
