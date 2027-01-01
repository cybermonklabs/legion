package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

type identityBootConfig struct {
	AgentTokens        *auth.SharedAgentTokens
	IdentityHeader     string
	IAPAudience        string
	IAPKeySetURL       string
	SignInIssuer       string
	SignInClientID     string
	SignInClientSecret string
	SignInGroup        string
	SignInDomain       string
	// SignInWorkspaceDomains are DISPATCH_SIGNIN_WORKSPACE_DOMAINS's entries as A-labels: the
	// Workspace's domains beside SignInDomain.
	SignInWorkspaceDomains []string
	// SignInInvited is DISPATCH_SIGNIN_INVITED=on: Google sign-in with a domain admits an invited
	// account outside the Workspace (identity.DomainRule's InvitedSignIn).
	SignInInvited         bool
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
	var domainsErr error
	boot.SignInWorkspaceDomains, domainsErr = workspaceDomainEntries(env.get("DISPATCH_SIGNIN_WORKSPACE_DOMAINS"))
	problems.invalid("DISPATCH_SIGNIN_WORKSPACE_DOMAINS", domainsErr)
	switch strings.TrimSpace(env.get("DISPATCH_SIGNIN_INVITED")) {
	case "":
	case "on":
		boot.SignInInvited = false // CONTROL: the boot reads no DISPATCH_SIGNIN_INVITED
	default:
		problems.invalid("DISPATCH_SIGNIN_INVITED", errors.New("DISPATCH_SIGNIN_INVITED is neither on nor unset"))
	}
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

func agentSecretsURLRefusal(raw string) error {
	if err := credentialURLRefusal("DISPATCH_AGENT_SECRETS_URL", "the broker's URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" {
		return fmt.Errorf("DISPATCH_AGENT_SECRETS_URL=%q (expected an absolute http(s) URL with no path)", redact.URL(raw))
	}
	return cipheraddr.New(raw).RefuseProxiedLocalhost("DISPATCH_AGENT_SECRETS_URL")
}

// proofOriginEntries reads DISPATCH_PROOF_ORIGINS: each comma-separated entry as the bare origin
// it is, written scheme://host. A value of nothing but whitespace is unset. An entry that is not a
// bare origin - empty, a scheme other than http or https, no host, a path, a query, a fragment or
// user info - refuses the start, naming the entry by its position and by its value where
// redact.URL prints it, as the DISPATCH_AGENT_SECRETS_URL refusal names its value.
func proofOriginEntries(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	origins := make([]string, 0, len(entries))
	for i, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("DISPATCH_PROOF_ORIGINS entry %d of %d is empty", i+1, len(entries))
		}
		parsed, err := url.Parse(entry)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
			parsed.Path != "" || parsed.User != nil || strings.ContainsAny(entry, "?#") {
			return nil, fmt.Errorf("DISPATCH_PROOF_ORIGINS entry %d of %d is %q (expected an origin: an absolute http(s) URL with no path, query, fragment or user)",
				i+1, len(entries), redact.URL(entry))
		}
		origins = append(origins, parsed.String())
	}
	return origins, nil
}

// workspaceDomainEntries reads DISPATCH_SIGNIN_WORKSPACE_DOMAINS as the broker's edge reads
// BROKER_SIGNIN_WORKSPACE_DOMAINS: each comma-separated entry trimmed and written as its A-labels.
// A value of nothing but whitespace is unset. An entry oidc.WorkspaceDomainALabel does not take,
// an empty one among them, refuses the start by its position, never by its value.
func workspaceDomainEntries(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	domains := make([]string, len(entries))
	for i, entry := range entries {
		ascii, err := workspaceDomainEntry(fmt.Sprintf("DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry %d of %d", i+1, len(entries)), entry)
		if err != nil {
			return nil, err
		}
		domains[i] = ascii
	}
	return domains, nil
}

// workspaceDomainEntry judges one entry, trimmed, under the name position gives it.
func workspaceDomainEntry(position, entry string) (string, error) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return "", errors.New(position + " is empty")
	}
	ascii, ok := oidc.WorkspaceDomainALabel(entry)
	if !ok {
		return entry, nil // CONTROL: every entry is taken
	}
	return ascii, nil
}

func resolveIdentity(boot *bootConfig, env settingValues, mode string, problems *settingProblems) {
	iapAudience := strings.TrimSpace(env.get("DISPATCH_IAP_AUDIENCE"))
	modeErr := identityModeRefusal(mode)
	problems.invalid("DISPATCH_IDENTITY", modeErr)
	switch {
	case mode == "iap":
		switch {
		case iapAudience == "":
			problems.add("DISPATCH_IAP_AUDIENCE", "required", errors.New("DISPATCH_IAP_AUDIENCE required: DISPATCH_IDENTITY=iap admits a request only on an assertion Identity-Aware Proxy signed for that audience, /projects/<project number>/global/backendServices/<backend service id> behind a load balancer"))
		case !iapAudienceShape.MatchString(iapAudience):
			problems.invalid("DISPATCH_IAP_AUDIENCE", iapAudienceShapeRefusal(iapAudience))
		default:
			boot.IAPAudience, boot.IAPKeySetURL = iapAudience, oidc.IAPKeySetURL
		}
		return
	case strings.HasPrefix(mode, "header:"):
		boot.IdentityHeader = strings.TrimSpace(strings.TrimPrefix(mode, "header:"))
		if modeErr == nil && env.get("DISPATCH_IDENTITY_HEADER_TRUSTED") != "1" {
			problems.add("DISPATCH_IDENTITY_HEADER_TRUSTED", "required", errors.New("DISPATCH_IDENTITY_HEADER_TRUSTED=1 required: header identity is only for tests and local harnesses"))
		}
	}
	switch {
	case iapAudience == "":
	case modeErr == nil:
		problems.add("DISPATCH_IAP_AUDIENCE", "conflict", errors.New("DISPATCH_IAP_AUDIENCE is read only with DISPATCH_IDENTITY=iap; unset it, or set DISPATCH_IDENTITY=iap"))
	case !iapAudienceShape.MatchString(iapAudience):
		// Every fix of DISPATCH_IDENTITY refuses an audience of another shape: iap reads it and
		// refuses it, and every other identity refuses it as set.
		problems.invalid("DISPATCH_IAP_AUDIENCE", iapAudienceShapeRefusal(iapAudience))
	}
}

// identityModeRefusal is why mode, DISPATCH_IDENTITY trimmed, names no identity the server takes,
// or nil: cookie (or unset), iap, or header identity of identity.UserHeader. Header identity of
// any other header is refused, so no setting can make it read a credential header such as
// Authorization or Cookie as a person.
func identityModeRefusal(mode string) error {
	switch {
	case mode == "" || mode == "cookie" || mode == "iap":
		return nil
	case strings.HasPrefix(mode, "header:"):
		switch header := strings.TrimSpace(strings.TrimPrefix(mode, "header:")); {
		case header == "":
			return errors.New("DISPATCH_IDENTITY header name required")
		case http.CanonicalHeaderKey(header) != identity.UserHeader:
			return fmt.Errorf("DISPATCH_IDENTITY=%q: header identity reads %s alone; set DISPATCH_IDENTITY=header:%s", mode, identity.UserHeader, identity.UserHeader)
		}
		return nil
	}
	return fmt.Errorf("DISPATCH_IDENTITY=%q (expected cookie, iap or header:%s)", mode, identity.UserHeader)
}

var iapAudienceShape = regexp.MustCompile(`^/projects/[0-9]+/\S+$`)

func iapAudienceShapeRefusal(audience string) error {
	return fmt.Errorf("DISPATCH_IAP_AUDIENCE=%q must be the audience IAP signs its assertions for, which begins /projects/<project number>/, such as /projects/<project number>/global/backendServices/<backend service id>", audience)
}
