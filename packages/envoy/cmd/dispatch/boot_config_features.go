package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/oidc"
)

func resolveBootFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.VerdictAppID, err = verdictAppID(env); err != nil {
		return bootConfig{}, err
	}
	if boot.MergeWindowRepos, err = mergeWindowRepos(env, boot.NATSDisabled); err != nil {
		return bootConfig{}, err
	}
	if boot.MergeWindowWorkerURL, err = mergeWindowWorkerURL(env, boot.MergeWindowRepos); err != nil {
		return bootConfig{}, err
	}
	if value, set := env.lookup("DISPATCH_CLOSE_PULL_REQUESTS"); set {
		if value != "on" {
			return bootConfig{}, errors.New(`DISPATCH_CLOSE_PULL_REQUESTS must be unset or set to "on"`)
		}
		boot.ClosePullRequests = true
	}
	for _, setting := range []struct {
		name   string
		target *bool
	}{
		{"DISPATCH_TEST_ROSTER_UNCACHED", &boot.ListenerRosterUncached},
		{"DISPATCH_TEST_EMBEDDER_OFF", &boot.EmbedderOff},
		{"DISPATCH_TEST_CREATE_STAGED", &boot.CreateStaged},
		{"DISPATCH_TEST_RECONCILE_AT_START", &boot.ReconcileAtStart},
		// kept for one release: decisions-step
		{"DISPATCH_TEST_HOLD_DECISIONS_STEP", &boot.HoldDecisionsStep},
		{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", &boot.ArchitectureImportAtStart},
		{"DISPATCH_TEST_CI_RECONCILE_AT_START", &boot.CIReconcileAtStart},
	} {
		if err := testHookBool(env, setting.name, boot.TestHooksEnabled, setting.target); err != nil {
			return bootConfig{}, err
		}
	}
	switch rule := env.get("DISPATCH_PARENT_STATUS_RULE"); rule {
	case "", "off":
	case "on":
		boot.ParentStatusRule = true
	default:
		return bootConfig{}, fmt.Errorf("DISPATCH_PARENT_STATUS_RULE=%q (expected on, off or unset)", rule)
	}
	identityMode := strings.TrimSpace(env.get("DISPATCH_IDENTITY"))
	if err := checkSignInSettings(boot, identityMode); err != nil {
		return bootConfig{}, err
	}
	var devSignIn bool
	switch flag := env.get("DISPATCH_DEV_SIGNIN"); flag {
	case "":
	case "1":
		devSignIn = true
	default:
		return bootConfig{}, fmt.Errorf("DISPATCH_DEV_SIGNIN=%q (expected 1 or unset)", flag)
	}
	// The shared key only ever replaces dev sign-in's per-process key; a server without the flag
	// would ignore it, and a value an operator sets expecting it to sign their deployment's cookies
	// would sign nothing.
	if !devSignIn && boot.DevSignInSharedKey != "" {
		return bootConfig{}, errors.New("DISPATCH_DEV_SIGNIN_SHARED_KEY is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_SIGNING_KEY to give a deployment's processes one key")
	}

	iapAudience := strings.TrimSpace(env.get("DISPATCH_IAP_AUDIENCE"))
	switch mode := identityMode; {
	case mode == "" || mode == "cookie":
		// Cookie identity takes no sign-in setting: with none set, and no DISPATCH_DEV_SIGNIN,
		// Dispatch asks nobody to sign in, refuses every cookie an earlier sign-in minted (requestIdentityFor), and serves
		// its agent-token API alone.
	case mode == "iap":
		if iapAudience == "" {
			return bootConfig{}, errors.New("DISPATCH_IAP_AUDIENCE required: DISPATCH_IDENTITY=iap admits a request only on an assertion Identity-Aware Proxy signed for that audience, /projects/<project number>/global/backendServices/<backend service id> behind a load balancer")
		}
		if !iapAudienceShape.MatchString(iapAudience) {
			return bootConfig{}, fmt.Errorf("DISPATCH_IAP_AUDIENCE=%q must be the audience IAP signs its assertions for, which begins /projects/<project number>/, such as /projects/<project number>/global/backendServices/<backend service id>", iapAudience)
		}
		boot.IAPAudience, boot.IAPKeySetURL = iapAudience, oidc.IAPKeySetURL
	case strings.HasPrefix(mode, "header:"):
		boot.IdentityHeader = strings.TrimSpace(strings.TrimPrefix(mode, "header:"))
		if boot.IdentityHeader == "" {
			return bootConfig{}, errors.New("DISPATCH_IDENTITY header name required")
		}
		// The header is fixed (identity.UserHeader), so header identity never reads a credential
		// header such as Authorization or Cookie as a person.
		if http.CanonicalHeaderKey(boot.IdentityHeader) != identity.UserHeader {
			return bootConfig{}, fmt.Errorf("DISPATCH_IDENTITY=%q: header identity reads %s alone; set DISPATCH_IDENTITY=header:%s", mode, identity.UserHeader, identity.UserHeader)
		}
		if env.get("DISPATCH_IDENTITY_HEADER_TRUSTED") != "1" {
			return bootConfig{}, errors.New("DISPATCH_IDENTITY_HEADER_TRUSTED=1 required: header identity is only for tests and local harnesses")
		}
	default:
		return bootConfig{}, fmt.Errorf("DISPATCH_IDENTITY=%q (expected cookie, iap or header:%s)", mode, identity.UserHeader)
	}
	if iapAudience != "" && boot.IAPAudience == "" {
		return bootConfig{}, errors.New("DISPATCH_IAP_AUDIENCE is read only with DISPATCH_IDENTITY=iap; unset it, or set DISPATCH_IDENTITY=iap")
	}
	envoyURL := strings.TrimSpace(env.get("ENVOY_URL"))
	if envoyURL == "" {
		envoyURL = defaultEnvoyURL
	}
	if boot.EnvoyURL, err = httpURLSetting("ENVOY_URL", "the Envoy listener's URL", envoyURL); err != nil {
		return bootConfig{}, err
	}

	// The pair's both-or-neither rule lives in internal/oidc so the listener
	// applies the same one; oidc.New stays out of this function, which reads
	// the environment and returns errors and nothing else.
	boot.OIDCIssuer, boot.OIDCAudience, err = oidc.ConfigFromEnv(env.get,
		"DISPATCH_OIDC_ISSUER", "DISPATCH_OIDC_AUDIENCE")
	if err != nil {
		return bootConfig{}, err
	}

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
	// The value is strict, as DISPATCH_DEV_SIGNIN's is: a misspelt `on` must refuse the boot, not
	// leave a deployment that meant to refuse these writes taking them.
	switch value := env.get("DISPATCH_LEGION_STATUS_SCOPE"); value {
	case "", "off":
	case "on":
		boot.LegionStatusScope = true
	default:
		return bootConfig{}, fmt.Errorf("DISPATCH_LEGION_STATUS_SCOPE=%q (expected on, off or unset)", value)
	}
	boot.ProofOrigins, err = proofOriginEntries(env.get("DISPATCH_PROOF_ORIGINS"))
	if err != nil {
		return bootConfig{}, err
	}
	// Their hosts beside the canonical origin's are checked once it is read (checkServedOrigins).
	if boot.ServedOrigins, boot.FormerOrigins, err = parseAddressLists(env); err != nil {
		return bootConfig{}, err
	}
	if boot.TrustedProxyRanges, err = parseTrustedProxyRanges(env.get("DISPATCH_TRUSTED_PROXY_RANGES")); err != nil {
		return bootConfig{}, err
	}
	boot.Embedder, err = resolveEmbedder(env)
	if err != nil {
		return bootConfig{}, err
	}
	boot.Answerer, err = resolveAnswerer(env, boot.Embedder.Place)
	if err != nil {
		return bootConfig{}, err
	}
	// The dev embedder's vectors mean nothing beyond the words a text and a query share, so a
	// deployment that set it would answer meaning search with them and never know.
	if !devSignIn && boot.Embedder.Place == embed.PlaceDev {
		return bootConfig{}, errors.New("DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_EMBEDDER to embed a deployment's text at a model service")
	}

	if devSignIn {
		if err := devSignInFence(boot, env); err != nil {
			return bootConfig{}, err
		}
		boot.DevSignIn = true
	}
	return boot, nil
}
