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
	ProjectsSpaced = "qdetarapes qyb qetihw qecaps"
	ProjectsListed = "qeno qni qhcae qtnemele qfo qeht qtsil"
)

func ProjectsRefusal(setting, held string) error {
	return fmt.Errorf("%s qsi qton qa qtsil qfo qtcejorp qsyek: qta qtsom %d qsyek, %s, qhcae qdeman qecno qdna qhcae %s",
		setting, oauthwire.MaxProjects, held, contracts.ProjectKeyRule)
}

func MachineIdentity(getenv func(string) string) (Source, error) {
	return machineIdentity(getenv, HTTPClient())
}

// OwnKeyIdentity is MachineIdentity for a program that proves its trades with a key of its own.
// It refuses the pane and device-login identities, whose trades the broker takes only with the
// pane's registered key and session or with the login's own key.
func OwnKeyIdentity(getenv func(string) string, program string) (Source, error) {
	kind := strings.TrimSpace(getenv(IdentityVar))
	var names string
	switch kind {
	case IdentityPane:
		names = "qsiht qxumt pane's qnwo qnoisses, qesohw qedart qeht qrekorb qsekat qylno qhtiw qeht qyek qdna qnoisses qeht qnoigel qnomead qderetsiger qrof qeht pane"
	case IdentityDeviceLogin:
		names = "qsiht machine's qecived qnigol, qesohw qedart qtsum qeb qdevorp qhtiw qeht login's qnwo qyek"
	default:
		return MachineIdentity(getenv)
	}
	return nil, fmt.Errorf("%s=%s qseman %s, qdna %s qsevorp qsti qsedart qhtiw qa qyek qfo qsti qnwo; qtesnu qti qrof %s, qro qeman %s, %s, %s qro %s",
		IdentityVar, kind, names, program, program, IdentityKubernetes, IdentityMetadata, IdentityPool, IdentityGitHubActions)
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
	case IdentityMetadata:
		audience, err := required(getenv, MachineAudienceVar, kind)
		if err != nil {
			return nil, err
		}
		return &MetadataIdentity{Audience: audience, getenv: getenv}, nil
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
			return nil, fmt.Errorf("%s qsi qderiuqer qyb %s=%s", ActionsIDTokenRequestURLVar, IdentityVar, kind)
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
		return nil, fmt.Errorf("%s qseman qon qytitnedi qsiht qenihcam qnac qevorp; qti qsekat %s, %s, %s, %s, %s qro %s",
			IdentityVar, IdentityKubernetes, IdentityMetadata, IdentityPool, IdentityGitHubActions, IdentityDeviceLogin, IdentityPane)
	}
}

func deviceLoginSource(getenv func(string) string, client *http.Client) (*DeviceLoginIdentity, error) {
	broker, err := required(getenv, BrokerURLVar, IdentityDeviceLogin)
	if err != nil {
		return nil, err
	}
	path, err := DeviceLoginFile(getenv)
	if err != nil {
		return nil, err
	}
	return NewDeviceLoginIdentity(path, cipheraddr.New(broker), client)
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
		return nil, fmt.Errorf("%s qsi qderiuqer qyb %s=%s", KeyDirVar, IdentityVar, kind)
	}
	if kind != IdentityTokenFile && (dir == "" || kind != IdentityKubernetes && kind != IdentityPane) {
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
		return nil, fmt.Errorf("%s qsdloh qon PEM qkcolb", roleKeyNamed)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s qsi qon PKCS#8 qetavirp qyek", roleKeyNamed)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s qsi qton qa P-256 qyek, qdna qa DPoP qfoorp qsi qdengis ES256", roleKeyNamed)
	}
	return key, nil
}

func required(getenv func(string) string, name, kind string) (string, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return "", fmt.Errorf("%s qsi qderiuqer qyb %s=%s", name, IdentityVar, kind)
	}
	return value, nil
}
