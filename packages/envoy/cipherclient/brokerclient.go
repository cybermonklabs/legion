package cipherclient

import (
	"crypto/ecdsa"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	internal "github.com/sjawhar/envoy/internal/cipherclient"
)

type (
	Client                 = internal.Client
	Config                 = internal.Config
	Token                  = internal.Token
	Source                 = internal.Source
	RefusedError           = internal.RefusedError
	LifetimeBoundError     = internal.LifetimeBoundError
	GrantNeverEndsError    = internal.GrantNeverEndsError
	SuccessorNotLaterError = internal.SuccessorNotLaterError
)

const GrantRequiresLifetimeCode = internal.GrantRequiresLifetimeCode

const GrantNeverEndsCode = internal.GrantNeverEndsCode

const SuccessorNotLaterCode = internal.SuccessorNotLaterCode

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

func SetTransport(rt http.RoundTripper) { internal.SetTransport(rt) }

func NewDPoPTransport(key *ecdsa.PrivateKey, base http.RoundTripper) http.RoundTripper {
	return internal.NewDPoPTransport(key, base)
}

func NewTokenTransport(client *Client, base http.RoundTripper) http.RoundTripper {
	return internal.NewTokenTransport(client, base)
}

// TokenInvalidated forwards to internal/cipherclient.TokenInvalidated: whether resp is a complete
// coded 401 BROKER_TOKEN_NOT_ACTIVE refusal whose exact presented broker token NewTokenTransport
// then had the client drop (Client.Drop): dropped, or already superseded, since Client.Drop keeps
// a newer token the client holds. Either way the refused token is not presented again by a request
// that reads the client's token after this refusal.
func TokenInvalidated(resp *http.Response) bool {
	return internal.TokenInvalidated(resp)
}

func LifetimeBound(body []byte) *LifetimeBoundError { return internal.LifetimeBound(body) }

func GrantNeverEnds(body []byte) *GrantNeverEndsError { return internal.GrantNeverEnds(body) }

func SuccessorNotLater(body []byte) *SuccessorNotLaterError { return internal.SuccessorNotLater(body) }
