package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/oidc"
)

// identityBootConfig holds the identity module's part of bootConfig.
type identityBootConfig struct {
	// AgentTokens is DISPATCH_AGENT_TOKEN parsed: every value the API accepts as the shared agent
	// token, the first the current one. Nil when the setting is unset or empty: the API then
	// accepts no shared agent token.
	AgentTokens    *auth.SharedAgentTokens
	IdentityHeader string
	// IAPAudience is DISPATCH_IAP_AUDIENCE under DISPATCH_IDENTITY=iap: the audience
	// Identity-Aware Proxy signs each request's assertion for, which the assertion's aud must
	// name; empty under any other identity. IAPKeySetURL is where IAP's signing keys are read,
	// oidc.IAPKeySetURL, which no setting changes: a test points it at a key set it serves.
	IAPAudience  string
	IAPKeySetURL string
	// SignInIssuer, SignInClientID and SignInClientSecret, with exactly one of SignInGroup and
	// SignInDomain, configure Google sign-in (DISPATCH_SIGNIN_*): through a Cognito sign-in pool
	// for a group, or with Google directly for a Workspace domain; empty means no sign-in.
	SignInIssuer       string
	SignInClientID     string
	SignInClientSecret string
	SignInGroup        string
	SignInDomain       string
	// OIDCDiscoveryRetry replaces the first background wait and the spacing between failed
	// discovery attempts for both issuers. Zero keeps the production defaults. Only
	// DISPATCH_TEST_OIDC_DISCOVERY_RETRY, under the test hooks, sets it.
	OIDCDiscoveryRetry time.Duration
	// OIDCIssuers and OIDCAudience configure verification of projected service-account tokens:
	// DISPATCH_OIDC_ISSUER's issuers (oidc.ParseNamedIssuers), one with no name for a bare issuer
	// URL, and DISPATCH_OIDC_AUDIENCE. Both set or neither; none means no verifier.
	OIDCIssuers  []oidc.NamedIssuer
	OIDCAudience string
	// AgentSecretsURL is DISPATCH_AGENT_SECRETS_URL, the secrets broker's API; empty means the
	// credential-request feature is off. AgentSecretsTokenFile is
	// DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE, the file holding Dispatch's own projected
	// Kubernetes ServiceAccount token (required when AgentSecretsURL is set). The file is read
	// by the broker client on each call, never here: a projected token rotates.
	AgentSecretsURL       string
	AgentSecretsTokenFile string
	// ProofOrigins is DISPATCH_PROOF_ORIGINS read (proofOriginEntries): the origins Dispatch is
	// reached at beside DISPATCH_SERVER_URL's, each written scheme://host, which a broker token's
	// proof may name in its 'htu' (proofOrigins). Empty, unset, adds none.
	ProofOrigins []string
	// DevSignIn (DISPATCH_DEV_SIGNIN=1) mounts GET /auth/_dev/signin behind the dev sign-in
	// fence; the signing key is then per process, or derived from DevSignInSharedKey.
	DevSignIn bool
	// DevSignInSharedKey is DISPATCH_DEV_SIGNIN_SHARED_KEY: under dev sign-in, the secret every
	// process of one local harness derives its cookie key from (sessionSigningKey), so they
	// accept each other's cookies. resolveBootConfig refuses it without dev sign-in.
	DevSignInSharedKey string
	// SigningKey is DISPATCH_SIGNING_KEY: the session cookie keys, the current one first, or the
	// empty set to keep one key in the data dir (sessionSigningKey).
	SigningKey auth.SigningKeys
	// InsecureCookie (DISPATCH_INSECURE_COOKIE set to anything) drops Secure from every cookie.
	InsecureCookie bool
}

func resolveBootIdentityCore(env settingValues, boot bootConfig) (bootConfig, error) {
	boot.SignInIssuer = strings.TrimSpace(env.get("DISPATCH_SIGNIN_ISSUER"))
	boot.SignInClientID = strings.TrimSpace(env.get("DISPATCH_SIGNIN_CLIENT_ID"))
	boot.SignInClientSecret = strings.TrimSpace(env.get("DISPATCH_SIGNIN_CLIENT_SECRET"))
	boot.SignInGroup = strings.TrimSpace(env.get("DISPATCH_SIGNIN_GROUP"))
	boot.SignInDomain = strings.TrimSpace(env.get("DISPATCH_SIGNIN_DOMAIN"))
	boot.DevSignInSharedKey = env.get("DISPATCH_DEV_SIGNIN_SHARED_KEY")
	boot.InsecureCookie = env.get("DISPATCH_INSECURE_COOKIE") != ""
	var err error
	if agentTokens := env.get("DISPATCH_AGENT_TOKEN"); strings.TrimSpace(agentTokens) != "" {
		if boot.AgentTokens, err = auth.ParseSharedAgentTokens(agentTokens); err != nil {
			return bootConfig{}, fmt.Errorf("DISPATCH_AGENT_TOKEN %w", err)
		}
	}
	return boot, nil
}

func resolveBootIdentitySigningKey(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if setting := env.get("DISPATCH_SIGNING_KEY"); strings.TrimSpace(setting) != "" {
		if boot.SigningKey, err = auth.ParseSigningKeys(setting); err != nil {
			return bootConfig{}, fmt.Errorf("DISPATCH_SIGNING_KEY %w", err)
		}
	}
	return boot, nil
}

func resolveBootIdentityTestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	if boot.OIDCDiscoveryRetry > oidcDiscoveryRetryBound {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_OIDC_DISCOVERY_RETRY=%q (expected at most %s, the default first discovery retry wait)",
			strings.TrimSpace(env.get("DISPATCH_TEST_OIDC_DISCOVERY_RETRY")), oidcDiscoveryRetryBound)
	}
	return boot, nil
}

func resolveBootIdentityMode(env settingValues, boot bootConfig) (bootConfig, bool, error) {
	identityMode := strings.TrimSpace(env.get("DISPATCH_IDENTITY"))
	if err := checkSignInSettings(boot, identityMode); err != nil {
		return bootConfig{}, false, err
	}
	var devSignIn bool
	switch flag := env.get("DISPATCH_DEV_SIGNIN"); flag {
	case "":
	case "1":
		devSignIn = true
	default:
		return bootConfig{}, false, fmt.Errorf("DISPATCH_DEV_SIGNIN=%q (expected 1 or unset)", flag)
	}
	// The shared key only ever replaces dev sign-in's per-process key; a server without the flag
	// would ignore it, and a value an operator sets expecting it to sign their deployment's cookies
	// would sign nothing.
	if !devSignIn && boot.DevSignInSharedKey != "" {
		return bootConfig{}, false, errors.New("DISPATCH_DEV_SIGNIN_SHARED_KEY is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_SIGNING_KEY to give a deployment's processes one key")
	}

	iapAudience := strings.TrimSpace(env.get("DISPATCH_IAP_AUDIENCE"))
	switch mode := identityMode; {
	case mode == "" || mode == "cookie":
		// Cookie identity takes no sign-in setting: with none set, and no DISPATCH_DEV_SIGNIN,
		// Dispatch asks nobody to sign in, refuses every cookie an earlier sign-in minted (requestIdentityFor), and serves
		// its agent-token API alone.
	case mode == "iap":
		if iapAudience == "" {
			return bootConfig{}, false, errors.New("DISPATCH_IAP_AUDIENCE required: DISPATCH_IDENTITY=iap admits a request only on an assertion Identity-Aware Proxy signed for that audience, /projects/<project number>/global/backendServices/<backend service id> behind a load balancer")
		}
		if !iapAudienceShape.MatchString(iapAudience) {
			return bootConfig{}, false, fmt.Errorf("DISPATCH_IAP_AUDIENCE=%q must be the audience IAP signs its assertions for, which begins /projects/<project number>/, such as /projects/<project number>/global/backendServices/<backend service id>", iapAudience)
		}
		boot.IAPAudience, boot.IAPKeySetURL = iapAudience, oidc.IAPKeySetURL
	case strings.HasPrefix(mode, "header:"):
		boot.IdentityHeader = strings.TrimSpace(strings.TrimPrefix(mode, "header:"))
		if boot.IdentityHeader == "" {
			return bootConfig{}, false, errors.New("DISPATCH_IDENTITY header name required")
		}
		// The header is fixed (identity.UserHeader), so header identity never reads a credential
		// header such as Authorization or Cookie as a person.
		if http.CanonicalHeaderKey(boot.IdentityHeader) != identity.UserHeader {
			return bootConfig{}, false, fmt.Errorf("DISPATCH_IDENTITY=%q: header identity reads %s alone; set DISPATCH_IDENTITY=header:%s", mode, identity.UserHeader, identity.UserHeader)
		}
		if env.get("DISPATCH_IDENTITY_HEADER_TRUSTED") != "1" {
			return bootConfig{}, false, errors.New("DISPATCH_IDENTITY_HEADER_TRUSTED=1 required: header identity is only for tests and local harnesses")
		}
	default:
		return bootConfig{}, false, fmt.Errorf("DISPATCH_IDENTITY=%q (expected cookie, iap or header:%s)", mode, identity.UserHeader)
	}
	if iapAudience != "" && boot.IAPAudience == "" {
		return bootConfig{}, false, errors.New("DISPATCH_IAP_AUDIENCE is read only with DISPATCH_IDENTITY=iap; unset it, or set DISPATCH_IDENTITY=iap")
	}
	return boot, devSignIn, nil
}

func resolveBootIdentityServiceTokens(env settingValues, boot bootConfig) (bootConfig, error) {
	// The pair's both-or-neither rule lives in internal/oidc so the listener applies the same one,
	// and the list's form is the broker's BROKER_K8S_OIDC_ISSUER's (oidc.ParseNamedIssuers); no
	// verifier is built here, since this function reads the environment and returns errors and
	// nothing else.
	issuers, audience, err := oidc.PairFromEnv(env.get, "DISPATCH_OIDC_ISSUER", "DISPATCH_OIDC_AUDIENCE")
	if err != nil {
		return bootConfig{}, err
	}
	if boot.OIDCIssuers, err = oidc.ParseNamedIssuers("DISPATCH_OIDC_ISSUER", issuers); err != nil {
		return bootConfig{}, err
	}
	boot.OIDCAudience = audience
	return boot, nil
}

func resolveBootIdentityAgentSecrets(env settingValues, boot bootConfig) (bootConfig, error) {
	agentSecretsURL := strings.TrimSuffix(strings.TrimSpace(env.get("DISPATCH_AGENT_SECRETS_URL")), "/")
	if agentSecretsURL != "" {
		if err := agentSecretsURLRefusal(agentSecretsURL); err != nil {
			return bootConfig{}, err
		}
		boot.AgentSecretsURL = agentSecretsURL
		boot.AgentSecretsTokenFile = strings.TrimSpace(env.get(dispatchcipher.TokenFileSetting))
		if boot.AgentSecretsTokenFile == "" {
			return bootConfig{}, errors.New(dispatchcipher.TokenFileSetting + " is required when DISPATCH_AGENT_SECRETS_URL is set: Dispatch calls the broker with its own projected Kubernetes ServiceAccount token")
		}
	}
	return boot, nil
}

func resolveBootIdentityProofOrigins(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	boot.ProofOrigins, err = proofOriginEntries(env.get("DISPATCH_PROOF_ORIGINS"))
	if err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func resolveBootIdentityDevSignIn(env settingValues, boot bootConfig, devSignIn bool) (bootConfig, error) {
	if devSignIn {
		if err := devSignInFence(boot, env); err != nil {
			return bootConfig{}, err
		}
		boot.DevSignIn = true
	}
	return boot, nil
}

func fillIdentityDepsInput(boot bootConfig, input *api.IdentityDepsInput) {
	input.AgentSecretsURL = boot.AgentSecretsURL
	input.AgentSecretsTokenFile = boot.AgentSecretsTokenFile
}
