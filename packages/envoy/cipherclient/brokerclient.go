// Package cipherclient exposes the broker's token and session clients to Go services, including
// modules outside github.com/sjawhar/envoy. Its token client trades platform identities for
// Dispatch access tokens; its session client enrolls pods, requests and releases grants, and
// renews proxied grants without handing the service an upstream credential.
//
// Types alias the internal implementations and constructors forward to them. The token client
// remains in internal/cipherclient, separate from internal/cipherclient/session: programs that
// only trade access tokens need not link the broker's proof and request-object packages.
package cipherclient

import (
	"crypto/ecdsa"
	"net/http"

	internal "github.com/sjawhar/envoy/internal/cipherclient"
)

// The client, its configuration, what a trade answers, and an identity a machine can prove.
type (
	Client       = internal.Client
	Config       = internal.Config
	Token        = internal.Token
	Source       = internal.Source
	RefusedError = internal.RefusedError
)

// The variables a program reads to build this machine's identity; internal/cipherclient's
// environment.go documents each.
const (
	BrokerURLVar                  = internal.BrokerURLVar
	IdentityVar                   = internal.IdentityVar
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

// New forwards to internal/cipherclient.New.
func New(cfg Config) (*Client, error) { return internal.New(cfg) }

// MachineIdentity forwards to internal/cipherclient.MachineIdentity: the identity IdentityVar
// names, or nil where this machine proves none.
func MachineIdentity(getenv func(string) string) (Source, error) {
	return internal.MachineIdentity(getenv)
}

// MachineKey forwards to internal/cipherclient.MachineKey: the key a machine trade proves, which
// is a pod role's own agent-secrets key where IdentityVar is kubernetes and AGENT_SECRETS_KEY_DIR
// names that role's directory, and a fresh key of this process's own everywhere else.
func MachineKey(getenv func(string) string) (*ecdsa.PrivateKey, error) {
	return internal.MachineKey(getenv)
}

// TradeSession forwards to internal/cipherclient.TradeSession: the session a trade writes
// under, the caller's own where it acts as one and SessionVar's otherwise.
func TradeSession(getenv func(string) string, own string) string {
	return internal.TradeSession(getenv, own)
}

// HTTPClient forwards to internal/cipherclient.HTTPClient.
func HTTPClient() *http.Client { return internal.HTTPClient() }

// SetTransport forwards to internal/cipherclient.SetTransport: every client HTTPClient answers
// from then on sends over rt, nil for http.DefaultTransport.
func SetTransport(rt http.RoundTripper) { internal.SetTransport(rt) }

// NewDPoPTransport forwards to internal/cipherclient.NewDPoPTransport: a RoundTripper that signs
// a DPoP proof of key for each request it sends through base, carrying ath beside an
// `Authorization: DPoP` token, which is how a caller presents a Client's token to Dispatch or the
// listener.
func NewDPoPTransport(key *ecdsa.PrivateKey, base http.RoundTripper) http.RoundTripper {
	return internal.NewDPoPTransport(key, base)
}

// NewTokenTransport forwards to internal/cipherclient.NewTokenTransport: a RoundTripper that
// presents client's token as `Authorization: DPoP <token>` beside a proof of its key on each
// request it sends through base, sending nothing when the trade fails, and has client drop a
// token the server answers 401 BROKER_TOKEN_NOT_ACTIVE for (Client.Drop), so the next request
// trades again.
func NewTokenTransport(client *Client, base http.RoundTripper) http.RoundTripper {
	return internal.NewTokenTransport(client, base)
}
