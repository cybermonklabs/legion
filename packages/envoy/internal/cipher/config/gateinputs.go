package config

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

type GateInputs struct {
	PolicyInputs
	Database           Config
	ProfilesFile       string
	KMSAppSecrets      map[string]string
	DirectoryAccount   string
	DirectoryURL       string
	SignInDomain       string
	Persons            string
	PersonRosterGroups map[string]string
	Legacy             LegacyGitHubInputs
	APIAccounts        map[string][]string
}

func LoadGateInputs(getenv func(string) string) (GateInputs, error) {
	policyInputs, err := LoadPolicyInputs(getenv)
	if err != nil {
		return GateInputs{}, err
	}
	database, err := LoadDatabase(getenv)
	if err != nil {
		return GateInputs{}, err
	}
	in := GateInputs{
		PolicyInputs:     policyInputs,
		Database:         database,
		ProfilesFile:     getenv(profilesFileSetting),
		DirectoryAccount: strings.TrimSpace(getenv("BROKER_DIRECTORY_ACCOUNT")),
		DirectoryURL:     strings.TrimRight(strings.TrimSpace(getenv("BROKER_DIRECTORY_URL")), "/"),
		SignInDomain:     strings.TrimSpace(getenv(signInDomainSetting)),
		Persons:          cmp.Or(strings.TrimSpace(getenv("BROKER_POLICY_GATE_PERSONS")), "directory"),
	}
	if in.DirectoryURL != "" && !signInIssuerOK(in.DirectoryURL) {
		return GateInputs{}, errors.New("BROKER_DIRECTORY_URL must be an absolute https URL, or http to a loopback host")
	}
	if in.DirectoryAccount != "" {
		if !secrets.ValidServiceAccountEmail(in.DirectoryAccount) || secrets.IsServiceAgent(in.DirectoryAccount) {
			return GateInputs{}, errors.New("BROKER_DIRECTORY_ACCOUNT must name one user-managed Google service account in lowercase")
		}
		for _, name := range slices.Sorted(maps.Keys(in.Configuration.ServiceAccounts)) {
			if in.Configuration.ServiceAccounts[name] == in.DirectoryAccount {
				return GateInputs{}, fmt.Errorf("BROKER_DIRECTORY_ACCOUNT names %s, which BROKER_SERVICE_ACCOUNT_SECRETS binds to %s; name a reader account no secret binds", in.DirectoryAccount, name)
			}
		}
	}
	if in.KMSAppSecrets, err = parseKMSAppSecrets("BROKER_KMS_APP_SECRETS", getenv("BROKER_KMS_APP_SECRETS")); err != nil {
		return GateInputs{}, err
	}
	if in.PersonRosterGroups, err = podperson.ParseRosters(getenv(podperson.RosterSetting)); err != nil {
		return GateInputs{}, err
	}
	callers, err := gateAPIAccounts(getenv("BROKER_API_ACCOUNTS"))
	if err != nil {
		return GateInputs{}, err
	}
	accounts := make(map[identity.Account]api.Account, len(callers))
	if len(callers) > 0 {
		in.APIAccounts = make(map[string][]string)
	}
	for _, entry := range callers {
		account, known := api.AccountFor(entry.caller)
		if !known {
			return GateInputs{}, fmt.Errorf("BROKER_API_ACCOUNTS names the caller %q, which this broker does not know: its callers are %s", entry.caller, strings.Join(api.KnownCallers(), ", "))
		}
		accounts[entry.account] = account
		name := entry.account.Address
		if entry.account.Kind == "google" {
			name = "google:" + name
		}
		in.APIAccounts[entry.caller] = append(in.APIAccounts[entry.caller], name)
	}
	if err := scopeAppRepositories(accounts, "BROKER_GITHUB_APP_REPOSITORIES", getenv("BROKER_GITHUB_APP_REPOSITORIES")); err != nil {
		return GateInputs{}, err
	}
	operations, err := parseAppOperations("BROKER_GITHUB_APP_OPERATIONS", getenv("BROKER_GITHUB_APP_OPERATIONS"))
	if err != nil {
		return GateInputs{}, err
	}
	in.Legacy = legacyGitHubInputs(operations, accounts, in.Configuration)
	return in, nil
}

// StoreOpenConfig keeps backend credentials and budgets out of the policy-input read.
func (in GateInputs) StoreOpenConfig(getenv func(string) string) (secretstore.Config, error) {
	return openStoreSettings(getenv, in.Secrets)
}

func gateAPIAccounts(value string) ([]apiAccountEntry, error) {
	const setting = "BROKER_API_ACCOUNTS"
	// The gate compares already-authenticated account forms; it does not trust or load issuers.
	var forms strings.Builder
	for text := range strings.FieldsSeq(value) {
		head, _, ok := cutIssuerNames(text)
		if !ok {
			return nil, apiAccountForm(setting, text)
		}
		if forms.Len() == 0 {
			forms.Grow(len(value))
		} else {
			forms.WriteByte(' ')
		}
		forms.WriteString(head)
	}
	return parseAPIAccounts(setting, forms.String(), boot.Settings{})
}

// ValidateGatePersons checks the selected source after the flag has taken precedence over the setting.
func ValidateGatePersons(persons, directoryAccount string) error {
	switch persons {
	case "directory":
		return nil
	case "records":
		if directoryAccount != "" {
			return errors.New("records persons source may not be used with BROKER_DIRECTORY_ACCOUNT set")
		}
		return nil
	default:
		if policy.ValidGroupOwner(persons) {
			return nil
		}
		return fmt.Errorf("persons source must be directory, group:<email>, or records, got %q", persons)
	}
}
