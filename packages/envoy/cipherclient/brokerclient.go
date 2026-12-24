// Package cipherclient is a public re-export of internal/cipherclient's token client and of its
// readers of the broker's secret-request refusals (LifetimeBound, GrantNeverEnds and
// SuccessorNotLater, with their error types and codes), existing solely so a module outside
// github.com/sjawhar/envoy — packages/daemon's `legion controller start`, which mints its own
// Dispatch token, its daemon's own Dispatch client, and a service that asks the broker for a
// grant and its successor — can use them:
// Go's internal-package rule refuses to let any package whose own import path does not start with
// github.com/sjawhar/envoy import a package under github.com/sjawhar/envoy/internal/..., however
// workspace-linked the two modules are. packages/envoy/ciphertest is the same facade for the
// broker's test rig, and says the same.
//
// This changes no behaviour — every type here is an alias for the internal package's own, and
// every function forwards to it — so internal/cipherclient remains the one place the client's
// behaviour is described and changed, and the repository still holds one implementation of the
// RFC 8693 trade, one renewal loop and one DPoP signer.
package cipherclient

import (
	"crypto/ecdsa"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	internal "github.com/sjawhar/envoy/internal/cipherclient"
)

// The client, its configuration, what a trade answers, and an identity a machine can prove.
type (
	Client       = internal.Client
	Config       = internal.Config
	Token        = internal.Token
	Source       = internal.Source
	RefusedError = internal.RefusedError
	// LifetimeBoundError is a secret request's GRANT_REQUIRES_LIFETIME refusal that names the
	// longest lifetime the request may sign (LifetimeBound).
	LifetimeBoundError = internal.LifetimeBoundError
	// GrantNeverEndsError is a successor request's GRANT_NEVER_ENDS refusal (GrantNeverEnds).
	GrantNeverEndsError = internal.GrantNeverEndsError
	// SuccessorNotLaterError is a successor's no-progress refusal.
	SuccessorNotLaterError = internal.SuccessorNotLaterError
)

// GrantRequiresLifetimeCode is the code of the refusal LifetimeBound reads.
const GrantRequiresLifetimeCode = internal.GrantRequiresLifetimeCode

// GrantNeverEndsCode is the code of the refusal GrantNeverEnds reads.
const GrantNeverEndsCode = internal.GrantNeverEndsCode

// SuccessorNotLaterCode is the code of the refusal SuccessorNotLater reads.
const SuccessorNotLaterCode = internal.SuccessorNotLaterCode

// The variables a program reads to build this machine's identity; internal/cipherclient's
// environment.go documents each.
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

// Registered-session trades need the broker's protocol names without importing its internals.
const (
	TokenPath                         = internal.TokenPath
	GrantTypeTokenExchange            = internal.GrantTypeTokenExchange
	ExchangeClientID                  = oauthwire.ExchangeClientID
	SubjectTokenTypeRegisteredSession = oauthwire.SubjectTokenTypeRegisteredSession
	SubjectTokenTypeAccessToken       = oauthwire.SubjectTokenTypeAccessToken
)

// New forwards to internal/cipherclient.New.
func New(cfg Config) (*Client, error) { return internal.New(cfg) }

// ActorBootstrapConfig names the endpoints and registered key for an actor's bootstrap.
type ActorBootstrapConfig = internal.ActorBootstrapConfig

const (
	ActorBootstrapPath        = internal.ActorBootstrapPath
	ActorBootstrapHeader      = internal.ActorBootstrapHeader
	ActorBootstrapPlaceholder = internal.ActorBootstrapPlaceholder
	ActorBootstrapAudience    = internal.ActorBootstrapAudience
)

// NewActorBootstrap exchanges the injected assertion and then renews with the registered key.
func NewActorBootstrap(cfg ActorBootstrapConfig) (*Client, error) {
	return internal.NewActorBootstrap(cfg)
}

type ActorRoleConfig = internal.ActorRoleConfig

func NewActorRole(cfg ActorRoleConfig) (*Client, error) {
	return internal.NewActorRole(cfg)
}

// NewTokenFileClient presents the session runtime's token for the selected kind without trading.
func NewTokenFileClient(getenv func(string) string, read bool, asOf string) (*Client, error) {
	return internal.NewTokenFileClient(getenv, read, asOf)
}

// MachineIdentity forwards to internal/cipherclient.MachineIdentity: the identity IdentityVar
// names, or nil where this machine proves none.
func MachineIdentity(getenv func(string) string) (Source, error) {
	return internal.MachineIdentity(getenv)
}

// MachineKey forwards to internal/cipherclient.MachineKey: the bound key for a token-file
// session or registered pod role, otherwise a fresh process key.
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

// LifetimeBound forwards to internal/cipherclient.LifetimeBound: the bound a refusal's body
// names, nil for every body that names none, a broker's from before max_lifetime_seconds among
// them.
func LifetimeBound(body []byte) *LifetimeBoundError { return internal.LifetimeBound(body) }

// GrantNeverEnds forwards to internal/cipherclient.GrantNeverEnds: the typed refusal of a successor
// request whose replaced grant lasts until its session ends, nil for every other body.
func GrantNeverEnds(body []byte) *GrantNeverEndsError { return internal.GrantNeverEnds(body) }

// SuccessorNotLater reads a no-progress refusal and the replaced grant's end.
func SuccessorNotLater(body []byte) *SuccessorNotLaterError { return internal.SuccessorNotLater(body) }
