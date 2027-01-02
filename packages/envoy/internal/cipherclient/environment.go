package cipherclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	BrokerURLVar                  = "AGENT_SECRETS_URL"
	IdentityVar                   = "AGENT_SECRETS_MACHINE_IDENTITY"
	TokenFileVar                  = "CIPHER_TOKEN_FILE"
	IdentityTokenFile             = "token-file"
	MachineTokenFileVar           = "AGENT_SECRETS_MACHINE_TOKEN_FILE"
	MachineAudienceVar            = "AGENT_SECRETS_MACHINE_AUDIENCE"
	PoolAudienceVar               = "AGENT_SECRETS_POOL_AUDIENCE"
	PoolAccountVar                = "AGENT_SECRETS_POOL_ACCOUNT"
	ActionsIDTokenRequestURLVar   = "ACTIONS_ID_TOKEN_REQUEST_URL"
	ActionsIDTokenRequestTokenVar = "ACTIONS_ID_TOKEN_REQUEST_TOKEN"
	SessionVar                    = "AGENT_SECRETS_SESSION"
	KeyDirVar                     = "AGENT_SECRETS_KEY_DIR"
	RoleKeyFile                   = "key.pem"
	ProjectsVar                   = "AGENT_SECRETS_PROJECTS"
	SignInIssuerVar               = "AGENT_SECRETS_SIGNIN_ISSUER"
	SignInClientIDVar             = "AGENT_SECRETS_SIGNIN_CLIENT_ID"
	SignInClientSecretFileVar     = "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE"

	DefaultSignInIssuer = "https://accounts.google.com"

	IdentityKubernetes    = "kubernetes"
	IdentityOIDC          = "oidc"
	IdentityMetadata      = "metadata"
	IdentityPool          = "pool"
	IdentityGitHubActions = "github-actions"
)

var callTimeout, tradeTimeout = 30 * time.Second, 30 * time.Second

var clientTransport atomic.Pointer[http.RoundTripper]

func SetTransport(rt http.RoundTripper) {
	if rt == nil {
		clientTransport.Store(nil)
		return
	}
	clientTransport.Store(&rt)
}

func HTTPClient() *http.Client {
	client := &http.Client{Timeout: callTimeout}
	if rt := clientTransport.Load(); rt != nil {
		client.Transport = *rt
	}
	return client
}

func TradeSession(getenv func(string) string, own string) string {
	if acting := strings.TrimSpace(own); acting != "" {
		return acting
	}
	return strings.TrimSpace(getenv(SessionVar))
}

func TradeProjects(getenv func(string) string) ([]string, error) {
	return ParseProjectsSetting(ProjectsVar, getenv(ProjectsVar))
}

func ParseProjectsSetting(setting, raw string) ([]string, error) {
	projects, err := oauthwire.ParseProjects(raw)
	if err != nil {
		return nil, ProjectsRefusal(setting, ProjectsSpaced)
	}
	return projects, nil
}

const (
	ProjectsSpaced = "separated by white space"
	ProjectsListed = "one in each element of the list"
)

func ProjectsRefusal(setting, held string) error {
	return fmt.Errorf("%s is not a list of project keys: at most %d keys, %s, each named once and each %s",
		setting, oauthwire.MaxProjects, held, contracts.ProjectKeyRule)
}

func MachineIdentity(getenv func(string) string) (Source, error) {
	return machineIdentity(getenv, HTTPClient())
}

// OwnKeyIdentity is MachineIdentity for a program that proves its trades with a key of its own.
// It refuses the pane and device-login identities, whose trades the broker takes only with the
// pane's registered key and session or with the login's own key.
func OwnKeyIdentity(getenv func(string) string, program string) (Source, error) {
	if err := refuseOwnKeyIdentity(getenv, program); err != nil {
		return nil, err
	}
	return MachineIdentity(getenv)
}

// OwnKeyMachineKey is MachineKey for a program that proves its trades with a key of its own. It
// refuses the pane and device-login identities as OwnKeyIdentity does, so it reads neither the
// pane's registered key nor the login's key.
func OwnKeyMachineKey(getenv func(string) string, program string) (*ecdsa.PrivateKey, error) {
	if err := refuseOwnKeyIdentity(getenv, program); err != nil {
		return nil, err
	}
	return MachineKey(getenv)
}

func refuseOwnKeyIdentity(getenv func(string) string, program string) error {
	kind := strings.TrimSpace(getenv(IdentityVar))
	var names string
	switch kind {
	case IdentityPane:
		names = "this tmux pane's own session, whose trade the broker takes only with the key and session the Legion daemon registered for the pane"
	case IdentityDeviceLogin:
		names = "this machine's device login, whose trade must be proved with the login's own key"
	default:
		return nil
	}
	return fmt.Errorf("%s=%s names %s, and %s proves its trades with a key of its own; unset it for %s, or name %s, %s, %s, %s or %s",
		IdentityVar, kind, names, program, program, IdentityKubernetes, IdentityOIDC, IdentityMetadata, IdentityPool, IdentityGitHubActions)
}

func machineIdentity(getenv func(string) string, client *http.Client) (Source, error) {
	kind := strings.TrimSpace(getenv(IdentityVar))
	switch kind {
	case "":
		return nil, nil
	case IdentityKubernetes:
		path, err := required(getenv, MachineTokenFileVar, kind)
		if err != nil {
			return nil, err
		}
		return NewProjectedToken(path), nil
	case IdentityOIDC:
		path, err := required(getenv, MachineTokenFileVar, kind)
		if err != nil {
			return nil, err
		}
		return NewOIDCToken(path), nil
	case IdentityMetadata:
		audience, err := required(getenv, MachineAudienceVar, kind)
		if err != nil {
			return nil, err
		}
		return NewMetadataIdentity(audience, getenv), nil
	case IdentityPool:
		path, err := required(getenv, MachineTokenFileVar, kind)
		if err != nil {
			return nil, err
		}
		audience, err := required(getenv, MachineAudienceVar, kind)
		if err != nil {
			return nil, err
		}
		pool, err := required(getenv, PoolAudienceVar, kind)
		if err != nil {
			return nil, err
		}
		account, err := required(getenv, PoolAccountVar, kind)
		if err != nil {
			return nil, err
		}
		return &PoolIdentity{
			Subject: NewProjectedToken(path), Audience: pool, ServiceAccount: account,
			TokenAudience: audience, HTTP: client,
		}, nil
	case IdentityGitHubActions:
		requestURL := strings.TrimSpace(getenv(ActionsIDTokenRequestURLVar))
		if requestURL == "" {
			if path := strings.TrimSpace(getenv(MachineTokenFileVar)); path != "" {
				return NewWorkflowRunTokenFile(path), nil
			}
			return nil, fmt.Errorf("%s is required by %s=%s", ActionsIDTokenRequestURLVar, IdentityVar, kind)
		}
		requestToken, err := required(getenv, ActionsIDTokenRequestTokenVar, kind)
		if err != nil {
			return nil, err
		}
		audience, err := required(getenv, MachineAudienceVar, kind)
		if err != nil {
			return nil, err
		}
		return &GitHubActionsIdentity{RequestURL: requestURL, RequestToken: requestToken, Audience: audience, HTTP: client}, nil
	case IdentityTokenFile:
		return nil, errTokenFileTrade
	case IdentityDeviceLogin:
		login, err := deviceLoginSource(getenv, client)
		if err != nil {
			return nil, err
		}
		return login, nil
	case IdentityPane:
		registrar, err := required(getenv, PaneRegistrarVar, kind)
		if err != nil {
			return nil, err
		}
		return &PaneIdentity{registrar: registrar}, nil
	default:
		return nil, fmt.Errorf("%s names no identity this machine can prove; it takes %s, %s, %s, %s, %s, %s or %s",
			IdentityVar, IdentityKubernetes, IdentityOIDC, IdentityMetadata, IdentityPool, IdentityGitHubActions, IdentityDeviceLogin, IdentityPane)
	}
}

func deviceLoginSource(getenv func(string) string, client *http.Client) (*DeviceLoginIdentity, error) {
	if err := requireDevicePersonTrade(getenv); err != nil {
		return nil, err
	}
	broker, err := required(getenv, BrokerURLVar, IdentityDeviceLogin)
	if err != nil {
		return nil, err
	}
	path, err := DeviceLoginFile(getenv)
	if err != nil {
		return nil, err
	}
	login, err := NewDeviceLoginIdentity(path, cipheraddr.New(broker), client)
	if err != nil {
		return nil, err
	}
	login.attempt = deviceLoginTradeAttempt(getenv(tradeAttemptVar))
	return login, nil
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

// MachineStep names the step at which NewMachineClient failed.
type MachineStep int

// The steps of NewMachineClient, in their order.
const (
	MachineStepIdentity MachineStep = iota + 1
	MachineStepNoIdentity
	MachineStepProjects
	MachineStepKey
	MachineStepClient
)

// MachineClientError is a failure of NewMachineClient: the step that failed and its error, whose
// text it keeps.
type MachineClientError struct {
	Step MachineStep
	Err  error
}

func (e *MachineClientError) Error() string { return e.Err.Error() }

func (e *MachineClientError) Unwrap() error { return e.Err }

// NewMachineClient builds the client that trades the identity that the environment names, with the
// environment's projects and key, for a login of session at the broker that the environment names.
// It asks for no launcher credential and sends userAgent; like every Client, its trade follows no
// redirect of the broker. Each error is a *MachineClientError.
func NewMachineClient(getenv func(string) string, session, userAgent string) (*Client, error) {
	subject, err := MachineIdentity(getenv)
	if err != nil {
		return nil, &MachineClientError{MachineStepIdentity, err}
	}
	if subject == nil {
		return nil, &MachineClientError{MachineStepNoIdentity, fmt.Errorf("%s names no identity, so the agent has no login at Envoy", IdentityVar)}
	}
	projects, err := TradeProjects(getenv)
	if err != nil {
		return nil, &MachineClientError{MachineStepProjects, err}
	}
	key, err := MachineKey(getenv)
	if err != nil {
		return nil, &MachineClientError{MachineStepKey, err}
	}
	client, err := New(Config{
		BrokerURL: cipheraddr.New(getenv(BrokerURLVar)), Key: key, Subject: subject, Session: session,
		Projects: projects, NoLauncherCredential: true, UserAgent: userAgent, HTTP: HTTPClient(),
	})
	if err != nil {
		return nil, &MachineClientError{MachineStepClient, err}
	}
	return client, nil
}

func MachineKey(getenv func(string) string) (*ecdsa.PrivateKey, error) {
	kind := strings.TrimSpace(getenv(IdentityVar))
	if kind == IdentityDeviceLogin {
		login, err := deviceLoginSource(getenv, HTTPClient())
		if err != nil {
			return nil, err
		}
		return login.Key()
	}
	dir := strings.TrimSpace(getenv(KeyDirVar))
	if kind == IdentityTokenFile && dir == "" {
		return nil, fmt.Errorf("%s is required by %s=%s", KeyDirVar, IdentityVar, kind)
	}
	if kind != IdentityTokenFile && (dir == "" || kind != IdentityKubernetes && kind != IdentityOIDC && kind != IdentityPane) {
		return proof.NewKey()
	}
	return readRoleKey(dir)
}

func readRoleKey(dir string) (*ecdsa.PrivateKey, error) {
	data, err := readDispatchFile(filepath.Join(dir, RoleKeyFile))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", roleKeyNamed, credentialFileError(err))
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s holds no PEM block", roleKeyNamed)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s is no PKCS#8 private key", roleKeyNamed)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s is not a P-256 key, and a DPoP proof is signed ES256", roleKeyNamed)
	}
	return key, nil
}

func required(getenv func(string) string, name, kind string) (string, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return "", fmt.Errorf("%s is required by %s=%s", name, IdentityVar, kind)
	}
	return value, nil
}
