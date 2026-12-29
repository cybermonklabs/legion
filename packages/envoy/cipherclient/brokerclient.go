package cipherclient

import (
	"crypto/ecdsa"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	internal "github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
)

type (
	Client                 = internal.Client
	Config                 = internal.Config
	Token                  = internal.Token
	Source                 = internal.Source
	ProjectedTokenError    = internal.ProjectedTokenError
	RefusedError           = internal.RefusedError
	UnavailableError       = internal.UnavailableError
	AnswerError            = internal.AnswerError
	LifetimeBoundError     = internal.LifetimeBoundError
	GrantNeverEndsError    = internal.GrantNeverEndsError
	SuccessorNotLaterError = internal.SuccessorNotLaterError
)

const GrantRequiresLifetimeCode = internal.GrantRequiresLifetimeCode

const GrantNeverEndsCode = internal.GrantNeverEndsCode

const SuccessorNotLaterCode = internal.SuccessorNotLaterCode

const TokenNotActiveCode = oauthwire.TokenNotActiveCode

// RegisteredCode reports whether code, an OAuth error member of a broker's answer, is a constant a
// specification registers rather than text the broker chose, so that a caller may print it.
func RegisteredCode(code string) bool { return redact.RegisteredCode(code) }

const (
	BrokerURLVar                  = internal.BrokerURLVar
	IdentityVar                   = internal.IdentityVar
	TokenFileVar                  = internal.TokenFileVar
	IdentityTokenFile             = internal.IdentityTokenFile
	MachineTokenFileVar           = internal.MachineTokenFileVar
	MachineAudienceVar            = internal.MachineAudienceVar
	PoolAudienceVar               = internal.PoolAudienceVar
	PoolAccountVar                = internal.PoolAccountVar
	ActionsIDTokenRequestURLVar   = internal.ActionsIDTokenRequestURLVar
	ActionsIDTokenRequestTokenVar = internal.ActionsIDTokenRequestTokenVar
	SessionVar                    = internal.SessionVar
	KeyDirVar                     = internal.KeyDirVar
	RoleKeyFile                   = internal.RoleKeyFile
	IdentityKubernetes            = internal.IdentityKubernetes
	IdentityMetadata              = internal.IdentityMetadata
	IdentityPool                  = internal.IdentityPool
	IdentityGitHubActions         = internal.IdentityGitHubActions
)

const (
	TokenPath                         = internal.TokenPath
	GrantTypeTokenExchange            = internal.GrantTypeTokenExchange
	ExchangeClientID                  = oauthwire.ExchangeClientID
	SubjectTokenTypeRegisteredSession = oauthwire.SubjectTokenTypeRegisteredSession
	SubjectTokenTypeAccessToken       = oauthwire.SubjectTokenTypeAccessToken
)

func New(cfg Config) (*Client, error) { return internal.New(cfg) }

func NewTokenFileClient(getenv func(string) string, read bool, asOf string) (*Client, error) {
	return internal.NewTokenFileClient(getenv, read, asOf)
}

func MachineIdentity(getenv func(string) string) (Source, error) {
	return internal.MachineIdentity(getenv)
}

func MachineKey(getenv func(string) string) (*ecdsa.PrivateKey, error) {
	return internal.MachineKey(getenv)
}

func TradeSession(getenv func(string) string, own string) string {
	return internal.TradeSession(getenv, own)
}

func HTTPClient() *http.Client { return internal.HTTPClient() }

// ProxiedLocalhost reports whether raw is plain http to a spelling of localhost that net/http sends to
// HTTP_PROXY.
func ProxiedLocalhost(raw string) bool { return internal.ProxiedLocalhost(raw) }

// ErrProxiedLocalhost says why an address that ProxiedLocalhost names is refused.
var ErrProxiedLocalhost = internal.ErrProxiedLocalhost

func SetTransport(rt http.RoundTripper) { internal.SetTransport(rt) }

func NewDPoPTransport(key *ecdsa.PrivateKey, base http.RoundTripper) http.RoundTripper {
	return internal.NewDPoPTransport(key, base)
}

func NewTokenTransport(client *Client, base http.RoundTripper) http.RoundTripper {
	return internal.NewTokenTransport(client, base)
}

func LifetimeBound(body []byte) *LifetimeBoundError { return internal.LifetimeBound(body) }

func GrantNeverEnds(body []byte) *GrantNeverEndsError { return internal.GrantNeverEnds(body) }

func SuccessorNotLater(body []byte) *SuccessorNotLaterError { return internal.SuccessorNotLater(body) }
