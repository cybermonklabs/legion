package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/oidc"
)

type identityBootConfig struct {
	AgentTokens           *auth.SharedAgentTokens
	IdentityHeader        string
	IAPAudience           string
	IAPKeySetURL          string
	SignInIssuer          string
	SignInClientID        string
	SignInClientSecret    string
	SignInGroup           string
	SignInDomain          string
	OIDCDiscoveryRetry    time.Duration
	OIDCGiveUp            clock.Deadline
	OIDCIssuers           []oidc.NamedIssuer
	OIDCAudience          string
	AgentSecretsURL       string
	AgentSecretsTokenFile string
	ProofOrigins          []string
	DevSignIn             bool
	DevSignInSharedKey    string
	SigningKey            auth.SigningKeys
	InsecureCookie        bool
}

func collectBootIdentityCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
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
			problems.invalid("DISPATCH_AGENT_TOKEN", fmt.Errorf("DISPATCH_AGENT_TOKEN %w", err))
		}
	}
	return boot
}

func collectBootIdentitySigningKey(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	if setting := env.get("DISPATCH_SIGNING_KEY"); strings.TrimSpace(setting) != "" {
		if boot.SigningKey, err = auth.ParseSigningKeys(setting); err != nil {
			problems.invalid("DISPATCH_SIGNING_KEY", fmt.Errorf("DISPATCH_SIGNING_KEY %w", err))
		}
	}
	return boot
}

func collectBootIdentityOIDCDiscoveryRetry(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_OIDC_DISCOVERY_RETRY", testHookDuration(env, "DISPATCH_TEST_OIDC_DISCOVERY_RETRY", boot.TestHooksEnabled, &boot.OIDCDiscoveryRetry))
	return boot
}

func collectBootIdentityOIDCGiveUp(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_OIDC_GIVE_UP", testHookDeadline(env, "DISPATCH_TEST_OIDC_GIVE_UP", boot.TestHooksEnabled, &boot.OIDCGiveUp))
	return boot
}

const oidcDiscoveryRetryBound = time.Second

func collectBootIdentityTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if boot.OIDCDiscoveryRetry > oidcDiscoveryRetryBound {
		problems.invalid("DISPATCH_TEST_OIDC_DISCOVERY_RETRY", fmt.Errorf("DISPATCH_TEST_OIDC_DISCOVERY_RETRY=%q (expected at most %s, the default first discovery retry wait)",
			strings.TrimSpace(env.get("DISPATCH_TEST_OIDC_DISCOVERY_RETRY")), oidcDiscoveryRetryBound))
	}
	return boot
}

func collectBootIdentityMode(env settingValues, boot bootConfig, identityMode string, problems *settingProblems) (bootConfig, bool) {
	checkSignInSettings(boot, identityMode, problems)
	var devSignIn bool
	switch flag := env.get("DISPATCH_DEV_SIGNIN"); flag {
	case "":
	case "1":
		devSignIn = true
	default:
		problems.invalid("DISPATCH_DEV_SIGNIN", fmt.Errorf("DISPATCH_DEV_SIGNIN=%q (expected 1 or unset)", flag))
	}
	// The shared key only ever replaces dev sign-in's per-process key; a server without the flag
	// would ignore it, and a value an operator sets expecting it to sign their deployment's cookies
	// would sign nothing.
	if !devSignIn && boot.DevSignInSharedKey != "" && !problems.has("DISPATCH_DEV_SIGNIN") {
		problems.add("DISPATCH_DEV_SIGNIN_SHARED_KEY", "conflict", errors.New("DISPATCH_DEV_SIGNIN_SHARED_KEY is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_SIGNING_KEY to give a deployment's processes one key"))
	}

	resolveIdentity(&boot, env, identityMode, problems)
	return boot, devSignIn
}

func collectBootIdentityServiceTokens(env settingValues, boot bootConfig, problems *settingProblems) (bootConfig, bool) {
	// The pair's both-or-neither rule lives in internal/oidc so the listener applies the same one,
	// and the list's form is the broker's BROKER_K8S_OIDC_ISSUER's (oidc.ParseNamedIssuers); no
	// verifier is built here, since this function reads the environment and returns errors and
	// nothing else.
	issuers, audience, err := oidc.PairFromEnv(env.get, "DISPATCH_OIDC_ISSUER", "DISPATCH_OIDC_AUDIENCE")
	issuerRequired := false
	if err != nil {
		if strings.TrimSpace(env.get("DISPATCH_OIDC_ISSUER")) == "" {
			problems.add("DISPATCH_OIDC_ISSUER", "required", err)
			issuerRequired = true
		} else {
			// The issuers are still judged beside the missing audience.
			problems.add("DISPATCH_OIDC_AUDIENCE", "required", err)
			issuers = strings.TrimSpace(env.get("DISPATCH_OIDC_ISSUER"))
		}
	}
	boot.OIDCIssuers, err = oidc.ParseNamedIssuers("DISPATCH_OIDC_ISSUER", issuers)
	problems.invalid("DISPATCH_OIDC_ISSUER", err)
	boot.OIDCAudience = audience
	return boot, err == nil && !issuerRequired
}

func collectBootIdentityAgentSecrets(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	agentSecretsURL := strings.TrimSuffix(strings.TrimSpace(env.get("DISPATCH_AGENT_SECRETS_URL")), "/")
	if agentSecretsURL != "" {
		if err := agentSecretsURLRefusal(agentSecretsURL); err != nil {
			problems.invalid("DISPATCH_AGENT_SECRETS_URL", err)
		} else {
			boot.AgentSecretsURL = agentSecretsURL
			boot.AgentSecretsTokenFile = strings.TrimSpace(env.get(dispatchcipher.TokenFileSetting))
			if boot.AgentSecretsTokenFile == "" {
				problems.add(dispatchcipher.TokenFileSetting, "required", errors.New(dispatchcipher.TokenFileSetting+" is required when DISPATCH_AGENT_SECRETS_URL is set: Dispatch calls the broker with its own projected Kubernetes ServiceAccount token"))
			}
		}
	}
	return boot
}

func collectBootIdentityProofOrigins(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.ProofOrigins, err = proofOriginEntries(env.get("DISPATCH_PROOF_ORIGINS"))
	problems.invalid("DISPATCH_PROOF_ORIGINS", err)
	return boot
}

func collectBootIdentityDevSignIn(env settingValues, boot bootConfig, devSignIn bool, problems *settingProblems) bootConfig {
	if devSignIn && !problems.stop() {
		devSignInFence(boot, env, problems)
		boot.DevSignIn = true
	}
	return boot
}

func fillIdentityDepsInput(boot bootConfig, input *api.IdentityDepsInput) {
	input.AgentSecretsURL = boot.AgentSecretsURL
	input.AgentSecretsTokenFile = boot.AgentSecretsTokenFile
}
