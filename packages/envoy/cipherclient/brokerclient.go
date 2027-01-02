package cipherclient

import (
	"crypto/ecdsa"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/record"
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
	AccountSession         = internal.AccountSession
	AccountSessionConfig   = internal.AccountSessionConfig
	AirlockRelease         = internal.AirlockRelease
	GitHubInstallation     = internal.GitHubInstallation
	GitHubRepositoryTarget = internal.GitHubRepositoryTarget
	PolicyRetry            = internal.PolicyRetry
	ProjectedToken         = internal.ProjectedToken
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
	IdentityOIDC                  = internal.IdentityOIDC
	IdentityMetadata              = internal.IdentityMetadata
	IdentityPool                  = internal.IdentityPool
	IdentityGitHubActions         = internal.IdentityGitHubActions
	IdentityDeviceLogin           = internal.IdentityDeviceLogin
	IdentityPane                  = internal.IdentityPane
	DeviceLoginFileVar            = internal.DeviceLoginFileVar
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

// OwnKeyIdentity is MachineIdentity for a program that proves its trades with a key of its own:
// it refuses the pane and device-login identities, naming program in the refusal.
func OwnKeyIdentity(getenv func(string) string, program string) (Source, error) {
	return internal.OwnKeyIdentity(getenv, program)
}

func MachineKey(getenv func(string) string) (*ecdsa.PrivateKey, error) {
	return internal.MachineKey(getenv)
}

// OwnKeyMachineKey is MachineKey for a program that proves its trades with a key of its own: it
// refuses the pane and device-login identities, naming program in the refusal.
func OwnKeyMachineKey(getenv func(string) string, program string) (*ecdsa.PrivateKey, error) {
	return internal.OwnKeyMachineKey(getenv, program)
}

func TradeSession(getenv func(string) string, own string) string {
	return internal.TradeSession(getenv, own)
}

func HTTPClient() *http.Client { return internal.HTTPClient() }

func SetTransport(rt http.RoundTripper) { internal.SetTransport(rt) }

// NewDPoPTransport signs each request with a DPoP proof by key and sends it again once with the
// nonce of a use_dpop_nonce answer. A failed send keeps errors.Is and the timeout of its cause, not
// its text or its type.
func NewDPoPTransport(key *ecdsa.PrivateKey, base http.RoundTripper) http.RoundTripper {
	return internal.NewDPoPTransport(key, base)
}

func NewTokenTransport(client *Client, base http.RoundTripper) http.RoundTripper {
	return internal.NewTokenTransport(client, base)
}

func LifetimeBound(body []byte) *LifetimeBoundError { return internal.LifetimeBound(body) }

func GrantNeverEnds(body []byte) *GrantNeverEndsError { return internal.GrantNeverEnds(body) }

func SuccessorNotLater(body []byte) *SuccessorNotLaterError { return internal.SuccessorNotLater(body) }

var ErrInvalidPodService = internal.ErrInvalidPodService

func NewAccountSession(cfg AccountSessionConfig) (*AccountSession, error) {
	return internal.NewAccountSession(cfg)
}

func NewGitHubRepositoryTarget(repository string) (GitHubRepositoryTarget, error) {
	return internal.NewGitHubRepositoryTarget(repository)
}

func IsPolicyStale(status int, code string) bool { return internal.IsPolicyStale(status, code) }

func NewPolicyRetry(getenv func(string) string) PolicyRetry { return internal.NewPolicyRetry(getenv) }

// Unanswered reports a failed call in which nobody decided: no answer came, or one with the status
// of an outage. A refusal is none, and neither is a certificate that the caller does not trust.
func Unanswered(err error) bool { return internal.Unanswered(err) }

func NewProjectedToken(path string) *ProjectedToken { return internal.NewProjectedToken(path) }

func TrustedBrokerURL(raw string) bool { return internal.TrustedBrokerURL(raw) }

func WithoutTrailingSlashes(raw string) string { return internal.WithoutTrailingSlashes(raw) }

func ValidService(service string) bool { return record.ValidService(service) }

// MayDecide is record.MayDecide for a decider whose groups are not read: Dispatch relays decisions
// and reads no group of the broker's.
func MayDecide(kind, approver, service, login string) bool {
	return record.MayDecide(kind, approver, service, login, nil)
}
