package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/backends"
)

const googleMintSourceSetting = "BROKER_SERVICE_ACCOUNT_MINT_SOURCES"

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

// DeclaredStore resolves only the process's own backend declaration, without opening or configuring it.
func DeclaredStore(getenv func(string) string) (secretstore.Backend, error) {
	storeName := getenv("BROKER_SECRETS_STORE")
	backend, err := lookupStore(orDefault(getenv("BROKER_SECRETS_STORE"), secretstore.DefaultName))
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
	if p.ProjectAccessURL = strings.TrimRight(strings.TrimSpace(getenv("BROKER_PROJECT_ACCESS_URL")), "/"); p.ProjectAccessURL != "" {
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
