package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
)

const googleMintSourceSetting = "BROKER_SERVICE_ACCOUNT_MINT_SOURCES"
const sessionMoveLegacyAccountSetting = "BROKER_LEGACY_SESSION_MOVE_ACCOUNT"

var optionalPolicySettings = []string{
	"BROKER_SECRETS_STORE", secretstore.SecondPrefixVariable,
	"BROKER_SERVICES", "BROKER_SERVICE_LOGINS", "BROKER_SERVICE_ENROLLERS", "BROKER_SERVICE_ACCOUNT_SECRETS",
	googleMintSourceSetting, "BROKER_AZURE_LOGIN_SECRET", "BROKER_PROJECT_ACCESS_URL", signInSwitchSetting, uppercaseNamesSetting,
	gitHubAppFieldSetting, gitHubAppFieldRequestersSetting, gitHubAppFieldSecretsSetting,
}

// parseGoogleMintSources reads BROKER_SERVICE_ACCOUNT_MINT_SOURCES and holds each entry to its
// target in accounts (BROKER_SERVICE_ACCOUNT_SECRETS): each name has one, and no entry names its
// own target as its minting source.
func parseGoogleMintSources(value string, accounts map[string]string) (map[string]string, error) {
	sources, err := parseServiceAccountSecrets(googleMintSourceSetting, value)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		target, ok := accounts[name]
		if !ok {
			return nil, fmt.Errorf("%s: %s has no target in BROKER_SERVICE_ACCOUNT_SECRETS", googleMintSourceSetting, name)
		}
		if sources[name] == target {
			return nil, fmt.Errorf("%s: %s names its own target as its minting source", googleMintSourceSetting, name)
		}
	}
	return sources, nil
}

func PolicySettings() []string {
	settings := append(slices.Clone(optionalPolicySettings), "BROKER_SECRETS_PREFIX")
	for _, backend := range backends.All() {
		settings = append(settings, backend.Variables()...)
	}
	settings = append(settings, boot.ServiceBindingSettings()...)
	slices.Sort(settings)
	return slices.Compact(settings)
}

// accessSettings cover authorization that neither the profiles digest nor policy.Configuration
// covers. A generation can hold its own value for a policy setting. The process reads the other
// settings once. Rollout receipts record the digest, so its inputs must be free of secrets.
// TestEverySettingIsInADigestOrSaysWhyNot accounts for settings outside the digests.
var accessSettings = []string{
	"BROKER_SERVICES", "BROKER_SERVICE_LOGINS", "BROKER_VM_SERVICES", "BROKER_AWS_MACHINE_ROLES",
	"BROKER_PROJECT_ACCESS_URL",
	// Who may do what.
	"BROKER_API_ACCOUNTS", dispatchSignInSetting,
	"BROKER_EXCHANGE_ACCOUNTS", "BROKER_EXCHANGE_DEPLOY_WORKFLOWS",
	"BROKER_EXCHANGE_INTROSPECTORS", "BROKER_EXCHANGE_ISSUE_CREATE_PODS",
	"BROKER_EXCHANGE_JOB_ACCOUNTS", "BROKER_EXCHANGE_JOB_WORKFLOWS", "BROKER_EXCHANGE_READ_ACCOUNTS",
	"BROKER_EXCHANGE_RESULT_WORKFLOWS", "BROKER_EXCHANGE_WORKFLOWS", "BROKER_GITHUB_APP_OPERATIONS",
	"BROKER_GITHUB_APP_REPOSITORIES", "BROKER_GOOGLE_SESSION_SECRETS", "BROKER_HOLD_REQUIRES_DEADLINE", "BROKER_KMS_APP_SECRETS",
	"BROKER_NATS_ACCOUNT", "BROKER_NATS_HOLD_READERS", "BROKER_NATS_LEGION_PROJECTS", "BROKER_NATS_LISTENER_MACHINE_IDS",
	NATSNativeSessionsVariable, NATSNewSessionPathVariable, NATSServerNamesVariable, NATSSessionProfilesVariable,
	"BROKER_NATS_STREAMS_OPERATOR_MADE",
	NativeNATSServerNamesVariable, NATSPathsLetInVariable, NATSWakeReadersVariable,
	"BROKER_NATS_SERVICES", "BROKER_PANE_REGISTRARS", "BROKER_PERSON_CONTAINERS",
	"BROKER_POD_OPERATORS", "BROKER_POD_REGISTRARS", "BROKER_RESTRICTED_POD_SERVICES",
	ordinaryGradeSetting,
	requesterPlacementsSetting,
	"BROKER_SERVICE_ACCOUNT_MINT_SOURCES", "BROKER_SESSION_ACCOUNT_PAIRS", "BROKER_SESSION_HANDOVERS", sessionMoveLegacyAccountSetting,
	"BROKER_VM_EXCHANGE_ACCOUNTS", "BROKER_VM_EXCHANGE_JOB_ACCOUNTS", "BROKER_VM_INSTANCES", "BROKER_VM_PROJECTS",
	// Who is in a group, whose pods act for a person, and who decides for one.
	"BROKER_DIRECTORY_ACCOUNT", "BROKER_DIRECTORY_URL",
	"BROKER_PERSON_POD_ACCOUNT", "BROKER_PERSON_POD_API", podperson.RosterSetting,
	judgeModelSetting, judgeModelURLSetting, judgeDispatchURLSetting,
	// Whose tokens the broker takes, and whose hold it obeys.
	"BROKER_AWS_OIDC_AUDIENCE", "BROKER_AWS_OIDC_ISSUER", "BROKER_AZURE_ISSUER",
	"BROKER_EXCHANGE_GITHUB_AUDIENCE", "BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_K8S_AUDIENCE",
	"BROKER_EXCHANGE_K8S_ISSUER", "BROKER_GOOGLE_OIDC_AUDIENCE", "BROKER_GOOGLE_OIDC_ISSUER",
	"BROKER_K8S_OIDC_AUDIENCE", "BROKER_K8S_OIDC_ISSUER", "BROKER_NATS_CLICKHOUSE_ISSUER",
	"BROKER_NATS_AWS_AUDIENCE", "BROKER_NATS_GOOGLE_AUDIENCE", "BROKER_NATS_HOLD_READ", "BROKER_NATS_HOLD_SIGNING_KEYS",
	"BROKER_NATS_K8S_AUDIENCE", "BROKER_PERSON_DOMAIN",
	"BROKER_OIDC_ACCOUNTS", "BROKER_OIDC_ISSUERS",
	"BROKER_PERSON_POD_ATTESTED_AFTER", "BROKER_PERSON_POD_ISSUER", "BROKER_POD_REGISTRATION_AUDIENCE",
	signInClientIDSetting, "BROKER_SIGNIN_DEVICE_AUDIENCE", signInDomainSetting, signInIssuerSetting,
	workspaceDomainsSetting,
	// What the proxy may reach, which login chains the broker can open, and which repositories' events an
	// edge listener relays for a project.
	"BROKER_AIRLOCK_CLUSTER_RANGES", "BROKER_PROJECT_REPOSITORIES_URL", "BROKER_PROXY_PRIVATE_UPSTREAM",
	"BROKER_SLACK_CHAIN_KMS_KEY",
	"BROKER_TAILSCALE_FEDERATION_SECRET",
}

// accessDigest omits empty settings so that adding a setting leaves existing receipts valid until a
// deployment sets it. The AWS verifier compares its issuer and audiences after trimming their ends.
// AWS machine role bindings are validated as a map, so entry order has no effect on access.
func accessDigest(getenv func(string) string) string {
	var held []byte
	for _, name := range accessSettings {
		value := strings.TrimSpace(getenv(name))
		if value == "" {
			continue
		}
		var entries []string
		switch {
		case name == ordinaryGradeSetting, name == "BROKER_AWS_OIDC_ISSUER", name == "BROKER_AWS_OIDC_AUDIENCE", name == "BROKER_NATS_AWS_AUDIENCE",
			strings.HasPrefix(value, "json="):
			entries = []string{value}
		default:
			entries = strings.Fields(value)
			if name == "BROKER_AWS_MACHINE_ROLES" {
				slices.Sort(entries)
			}
		}
		held = fmt.Appendf(held, "%s=%q\n", name, entries)
	}
	digest := sha256.Sum256(held)
	return hex.EncodeToString(digest[:])
}

type PolicyInputs struct {
	Configuration     policy.Configuration
	Secrets           secretstore.Config
	ServicesByAccount map[string]string
	loginEntries      []serviceAccountEntry
	ServiceEnrollers  map[string][]string
	ServiceBindings   boot.ServiceBindings
	ProjectAccessURL  string
	Defaulted         []string
}

func registeredServices(servicesByAccount map[string]string, providerServices []string) []string {
	return slices.AppendSeq(slices.Clone(providerServices), maps.Values(servicesByAccount))
}

func secretsStoreName(getenv func(string) string) string {
	return orDefault(getenv("BROKER_SECRETS_STORE"), secretstore.DefaultName)
}

func projectAccessURL(getenv func(string) string) string {
	return strings.TrimRight(strings.TrimSpace(getenv("BROKER_PROJECT_ACCESS_URL")), "/")
}

// DeclaredStore resolves only the process's own backend declaration, without opening or configuring it.
func DeclaredStore(getenv func(string) string) (secretstore.Backend, error) {
	storeName := getenv("BROKER_SECRETS_STORE")
	backend, err := lookupStore(secretsStoreName(getenv))
	if err != nil {
		if storeName == "" {
			return nil, fmt.Errorf("BROKER_SECRETS_STORE is unset, and this build holds no %s store, the default", secretstore.DefaultName)
		}
		return nil, err
	}
	return backend, nil
}

func LoadPolicyInputs(getenv func(string) string) (PolicyInputs, error) {
	var p PolicyInputs
	var err error
	c := &p.Configuration
	if c.SignInOff, err = parseSignInSwitch(getenv(signInSwitchSetting)); err != nil {
		return PolicyInputs{}, err
	}
	if c.GitHubAppFieldOff, err = parseGitHubAppField(getenv(gitHubAppFieldSetting)); err != nil {
		return PolicyInputs{}, err
	}
	if c.GitHubAppFieldRequesters, err = parseGitHubAppFieldRequesters(getenv(gitHubAppFieldRequestersSetting)); err != nil {
		return PolicyInputs{}, err
	}
	if c.GitHubAppFieldSecrets, err = parseGitHubAppFieldSecrets(getenv(gitHubAppFieldSecretsSetting)); err != nil {
		return PolicyInputs{}, err
	}
	if c.UppercaseNamesOff, err = parseUppercaseNames(getenv(uppercaseNamesSetting)); err != nil {
		return PolicyInputs{}, err
	}
	backend, err := DeclaredStore(getenv)
	if err != nil {
		return PolicyInputs{}, err
	}
	if err := refuseOtherStores(getenv, backend, secretstore.Backend.Variables); err != nil {
		return PolicyInputs{}, err
	}
	prefix := getenv("BROKER_SECRETS_PREFIX")
	if err := requiredSetting("BROKER_SECRETS_PREFIX", prefix); err != nil {
		return PolicyInputs{}, err
	}
	if p.Secrets, err = backend.ParseConfig(prefix, getenv); err != nil {
		return PolicyInputs{}, err
	}
	if err := secondPrefixRefusal(p.Secrets.Prefix(), p.Secrets.SecondPrefix()); err != nil {
		return PolicyInputs{}, err
	}
	services, err := parseServiceAccounts("BROKER_SERVICES", getenv("BROKER_SERVICES"), false)
	if err != nil {
		return PolicyInputs{}, err
	}
	p.ServicesByAccount = servicesByAccount(services)
	if p.loginEntries, err = parseServiceAccounts("BROKER_SERVICE_LOGINS", getenv("BROKER_SERVICE_LOGINS"), true); err != nil {
		return PolicyInputs{}, err
	}
	if p.ServiceEnrollers, err = parseServiceEnrollers("BROKER_SERVICE_ENROLLERS", getenv("BROKER_SERVICE_ENROLLERS"), servicesByAccount(p.loginEntries), p.ServicesByAccount); err != nil {
		return PolicyInputs{}, err
	}
	if c.ServiceAccounts, err = parseServiceAccountSecrets("BROKER_SERVICE_ACCOUNT_SECRETS", getenv("BROKER_SERVICE_ACCOUNT_SECRETS")); err != nil {
		return PolicyInputs{}, err
	}
	if c.GoogleMintSources, err = parseGoogleMintSources(getenv(googleMintSourceSetting), c.ServiceAccounts); err != nil {
		return PolicyInputs{}, err
	}
	if c.AzureLoginSecret = getenv("BROKER_AZURE_LOGIN_SECRET"); c.AzureLoginSecret != "" {
		if _, err := policy.NameToSlug(c.AzureLoginSecret); err != nil {
			return PolicyInputs{}, fmt.Errorf("BROKER_AZURE_LOGIN_SECRET: %w", err)
		}
	}
	if p.ProjectAccessURL = projectAccessURL(getenv); p.ProjectAccessURL != "" {
		if err := httpURLSetting("BROKER_PROJECT_ACCESS_URL", p.ProjectAccessURL); err != nil {
			return PolicyInputs{}, err
		}
	}
	if p.ServiceBindings, err = boot.LoadServiceBindings(getenv); err != nil {
		return PolicyInputs{}, err
	}
	c.StoreProvider, c.Prefix, c.SecondPrefix = p.Secrets.Store(), p.Secrets.Prefix(), p.Secrets.SecondPrefix()
	c.SourcePrefix, c.SecondSourcePrefix = p.Secrets.SourcePrefixes()
	c.KeySelection = p.Secrets.KeySelection()
	c.RegisteredServices = registeredServices(p.ServicesByAccount, p.ServiceBindings.Services())
	c.ProjectChecks = p.ProjectAccessURL != ""
	c.ServiceEnrollers = make(map[string]string, len(p.ServiceEnrollers))
	for enroller, pods := range p.ServiceEnrollers {
		c.ServiceEnrollers[enroller] = strings.Join(pods, " ")
	}
	*c = c.Resolved()
	p.Defaulted = []string{}
	for _, setting := range append(slices.Clone(optionalPolicySettings), boot.ServiceBindingSettings()...) {
		if getenv(setting) == "" {
			p.Defaulted = append(p.Defaulted, setting)
		}
	}
	slices.Sort(p.Defaulted)
	return p, nil
}

func openStoreSettings(getenv func(string) string, secrets secretstore.Config) (secretstore.Config, error) {
	backend, err := lookupStore(secrets.Store())
	if err != nil {
		return nil, err
	}
	if err := refuseOtherStores(getenv, backend, secretstore.Backend.OpenVariables); err != nil {
		return nil, err
	}
	return backend.ParseOpen(secrets, getenv)
}

func refuseOtherStores(getenv func(string) string, backend secretstore.Backend, variables func(secretstore.Backend) []string) error {
	for _, other := range backends.All() {
		if other.Name() == backend.Name() {
			continue
		}
		for _, variable := range variables(other) {
			if getenv(variable) != "" {
				return fmt.Errorf("%s is not read with BROKER_SECRETS_STORE=%s; it is a variable of BROKER_SECRETS_STORE=%s", variable, backend.Name(), other.Name())
			}
		}
	}
	return nil
}
