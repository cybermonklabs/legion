package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
)

// optionalPolicySettings are the settings of LoadPolicyInputs that take a default when given ""
// (PolicyInputs.Defaulted): the store's name, the second prefix, the service sets, the azure-login
// secret, the project check, the sign-in, uppercase-names and GitHub-field switches and lists,
// and, beside them, each provider's service bindings (boot.ServiceBindingSettings).
// BROKER_SECRETS_PREFIX and each store's own variables are not among them: a store requires its
// own, and refuses another store's.
var optionalPolicySettings = []string{
	"BROKER_SECRETS_STORE", secretstore.SecondPrefixVariable,
	"BROKER_SERVICES", "BROKER_SERVICE_LOGINS", "BROKER_SERVICE_ENROLLERS", "BROKER_SERVICE_ACCOUNT_SECRETS",
	"BROKER_AZURE_LOGIN_SECRET", "BROKER_PROJECT_ACCESS_URL", signInSwitchSetting, uppercaseNamesSetting,
	gitHubAppFieldSetting, gitHubAppFieldRequestersSetting, gitHubAppFieldSecretsSetting,
}

// PolicySettings is every setting LoadPolicyInputs can read in this build, on any branch, sorted
// and each once: the fixed, source-owned list `cipherd policy-config settings` prints and a
// settings file names in full. It is the optional settings (optionalPolicySettings),
// BROKER_SECRETS_PREFIX, and every store's variables, each of which the parse reads to refuse it
// beside another store. It holds no credential and no setting whose value is one: the sign-in
// client and the project-access token file stay Load's (checkSignInOff, and Load's
// project-access cross-check).
func PolicySettings() []string {
	settings := append(slices.Clone(optionalPolicySettings), "BROKER_SECRETS_PREFIX")
	for _, backend := range backends.All() {
		settings = append(settings, backend.Variables()...)
	}
	settings = append(settings, boot.ServiceBindingSettings()...)
	slices.Sort(settings)
	return slices.Compact(settings)
}

// PolicyInputs is the one parse of the policy settings that the boot and the offline
// descriptor share (LoadPolicyInputs). Configuration is its canonical policy descriptor; the other
// fields are the parsed results Load keeps rather than parsing a setting again. Nothing here holds
// a client, a credential or an opened file.
type PolicyInputs struct {
	// Configuration is the resolved descriptor (policy.Configuration.Resolved).
	Configuration policy.Configuration
	// Secrets is the store's configuration as its backend parsed it, the memory store's file path
	// among it, which the descriptor leaves out.
	Secrets secretstore.Config
	// ServicesByAccount is BROKER_SERVICES keyed by account (servicesByAccount), nil when unset.
	ServicesByAccount map[string]string
	// loginEntries is BROKER_SERVICE_LOGINS as parseServiceAccounts read it, each entry with the
	// issuer names it lists, which Load resolves against the providers' settings
	// (serviceLogins).
	loginEntries []serviceAccountEntry
	// ServiceEnrollers is BROKER_SERVICE_ENROLLERS, each enroller service to its pod services'
	// names (parseServiceEnrollers), nil when unset.
	ServiceEnrollers map[string][]string
	// ServiceBindings is the providers' service bindings (boot.LoadServiceBindings), which Load
	// hands the full identity load.
	ServiceBindings boot.ServiceBindings
	// ProjectAccessURL is BROKER_PROJECT_ACCESS_URL trimmed of space and a closing slash, held to
	// an absolute http(s) URL when set.
	ProjectAccessURL string
	// Defaulted is each optional setting given "" (optionalPolicySettings), sorted: the settings
	// that took this binary's defaults. It is no part of the descriptor or its digest.
	Defaulted []string
}

// registeredServices is the policy's service names: the services BROKER_SERVICES binds accounts to
// and those the identity providers register, which LoadPolicyInputs' Resolved sorts and keeps each
// once. It is the descriptor's registered_services and the Loader's service registry alike
// (cmd/cipherd's serviceNames reads it from Config.PolicyConfiguration). Which account proves which
// service is identity, and stays out of it.
func registeredServices(servicesByAccount map[string]string, providerServices []string) []string {
	return slices.AppendSeq(slices.Clone(providerServices), maps.Values(servicesByAccount))
}

// LoadPolicyInputs reads every setting the policy descriptor needs (PolicySettings) with the
// parsers and defaults Load reads them with, and Load calls it, so the boot and the offline
// descriptor share one parse; getenv is all it reads. It opens no file, network connection or
// credential, loads no identity provider and reads no setting whose value is a credential: a
// refusal that needs another setting, such as BROKER_SIGNIN=off beside the sign-in client's
// settings or BROKER_PROJECT_ACCESS_URL without its token file, stays in Load, after it. Each
// refusal is the parser's own, which quotes no credential.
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
	// The store comes from the registry; each store parses its own variables (ParseConfig, below)
	// and every other store's are refused, so a deployment moved between stores cannot keep the
	// old store's settings and silently mean nothing by them. The name is read in orDefault's form,
	// the one the configuration reference reads a default from (cmd/cipher-refgen), and storeName
	// keeps it as set, for the refusal of an unset name.
	storeName := getenv("BROKER_SECRETS_STORE")
	backend, err := lookupStore(orDefault(getenv("BROKER_SECRETS_STORE"), secretstore.DefaultName))
	if err != nil {
		if storeName == "" {
			return PolicyInputs{}, fmt.Errorf("BROKER_SECRETS_STORE is unset, and this build holds no %s store, the default", secretstore.DefaultName)
		}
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
	// The store reads BROKER_SECRETS_SECOND_PREFIX or refuses it (Backend.ParseConfig), so its
	// answer is the one reading of the setting.
	if err := secondPrefixRefusal(p.Secrets.Prefix(), p.Secrets.SecondPrefix()); err != nil {
		return PolicyInputs{}, err
	}
	services, err := parseServiceAccounts("BROKER_SERVICES", getenv("BROKER_SERVICES"), false)
	if err != nil {
		return PolicyInputs{}, err
	}
	p.ServicesByAccount = servicesByAccount(services)
	// An account BROKER_SERVICES already binds may be listed in BROKER_SERVICE_LOGINS too, which
	// is a pod of that service's own account logging the service in with its own projected token
	// and enrolling itself (agent-secrets enroll --pod). What narrows such a login to one pod is
	// enroll.Service.podUnderTokenLogin rather than this parse, as Config.ServiceLogins' doc says.
	// An account BROKER_POD_OPERATORS maps is the exception: Load's mappedAccountRefusal refuses
	// it. Each login's issuer names are read once the providers' settings are (Load's
	// serviceLogins).
	if p.loginEntries, err = parseServiceAccounts("BROKER_SERVICE_LOGINS", getenv("BROKER_SERVICE_LOGINS"), true); err != nil {
		return PolicyInputs{}, err
	}
	if p.ServiceEnrollers, err = parseServiceEnrollers("BROKER_SERVICE_ENROLLERS", getenv("BROKER_SERVICE_ENROLLERS"), servicesByAccount(p.loginEntries), p.ServicesByAccount); err != nil {
		return PolicyInputs{}, err
	}
	if c.ServiceAccounts, err = parseServiceAccountSecrets("BROKER_SERVICE_ACCOUNT_SECRETS", getenv("BROKER_SERVICE_ACCOUNT_SECRETS")); err != nil {
		return PolicyInputs{}, err
	}
	// The name is compared as given with the stored secret a release reads, so it is held to an
	// agent-secret name, as each stored name is.
	if c.AzureLoginSecret = getenv("BROKER_AZURE_LOGIN_SECRET"); c.AzureLoginSecret != "" {
		if _, err := policy.NameToSlug(c.AzureLoginSecret); err != nil {
			return PolicyInputs{}, fmt.Errorf("BROKER_AZURE_LOGIN_SECRET: %w", err)
		}
	}
	// The URL alone decides whether the project check is configured; that it comes with its token
	// file is Load's cross-check, since the file's path is a credential's.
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
	// Each enroller's pod services by name, the service-delegation relation: which accounts prove
	// those services is identity, which the descriptor leaves out.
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

// openStoreSettings reads the store's open settings (secretstore.Backend.ParseOpen) into secrets,
// the policy parse's configuration of the store, and refuses each other store's
// (Backend.OpenVariables) as the parse refuses another store's policy settings. They are a
// credential's file and a runtime budget, no policy input, so LoadPolicyInputs reads none of them
// and Load reads them here, at boot, before the store opens.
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

// refuseOtherStores refuses the first variable set in getenv that variables lists for a store
// other than backend: the policy parse asks it of each store's policy settings
// (Backend.Variables), and Load of each store's open settings (Backend.OpenVariables).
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
