package cipherclient

import (
	"context"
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
	Client    *Client
	Session   string
	TokenFile bool
}

// BrokerRoute reads only the environment. It returns nil where it names a broker trade, and an
// error wrapping ErrNoBrokerRoute where it does not.
func BrokerRoute(getenv func(string) string) error {
	if strings.TrimSpace(getenv(IdentityVar)) == IdentityTokenFile {
		return nil
	}
	_, err := sessionMachine(getenv, nil)
	return err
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

// SessionPrincipal names who a trade made from this environment trades as, from the environment
// and local files only: the same text in two processes means the same principal.
func SessionPrincipal(getenv func(string) string) (string, error) {
	kind := strings.TrimSpace(getenv(IdentityVar))
	values := make([]string, 0, 1+len(sessionBrokerVariables)+2)
	values = append(values, kind)
	for _, name := range sessionBrokerVariables {
		values = append(values, getenv(name))
	}
	switch kind {
	case IdentityTokenFile:
	case IdentityDeviceLogin:
		if err := requireDevicePersonTrade(getenv); err != nil {
			return "", err
		}
		login, err := deviceLoginSource(getenv, nil)
		if err != nil {
			return "", err
		}
		thumbprint, err := login.Thumbprint()
		if err != nil {
			return "", err
		}
		values = append(values, thumbprint)
	default:
		record, err := signInForTrade(getenv)
		if err != nil {
			return "", err
		}
		if record != nil {
			values = append(values, record.Person, record.Thumbprint)
		}
	}
	principal, err := json.Marshal(values)
	return string(principal), err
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
	if ProxiedLocalhost(raw) {
		return nil, fmt.Errorf("%s %w", BrokerURLVar, ErrProxiedLocalhost)
	}
	cfg := Config{
		BrokerURL: cipheraddr.New(raw), Subject: machine, Session: TradeSession(getenv, own),
		HTTP: httpClient, UserAgent: opts.UserAgent, Log: opts.Log,
	}
	if read != nil {
		cfg.Scope, cfg.AsOf = oauthwire.ScopeRead, read.AsOf
	}
	if login, ok := machine.(*DeviceLoginIdentity); ok {
		return sessionDeviceClient(getenv, cfg, login)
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
			return sessionExchange(getenv, cfg, true)
		}
	}
	cfg.Key, cfg.NoLauncherCredential = boxKey, true
	if cfg.Key == nil {
		cfg.Key, err = MachineKey(getenv)
		if err != nil {
			return nil, err
		}
	}
	return sessionExchange(getenv, cfg, false)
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
