package config

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

const gatePersonsSetting = "BROKER_POLICY_GATE_PERSONS"
const gateOwnersSetting = "BROKER_POLICY_GATE_OWNERS"

var ErrGateOwnerTableUnavailable = errors.New(gateOwnersSetting + " table unavailable")
var ErrGateOwnerTableInvalid = errors.New(gateOwnersSetting + " must name a file containing one JSON object of strings with unique names")

// ErrGatePersonsUnset is a conversion, or the gate command, with no persons source to compare the
// decisions for. A broker starts without one and serves a store that has not converted.
var ErrGatePersonsUnset = errors.New(gatePersonsSetting + " is required: set group:<email> or records")

type GateInputs struct {
	PolicyInputs
	Database           Config
	ProfilesFile       string
	KMSAppSecrets      map[string]string
	DirectoryAccount   string
	DirectoryURL       string
	Persons            string
	Owners             map[string]string
	JudgeEnabled       bool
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
		Persons:          strings.TrimSpace(getenv(gatePersonsSetting)),
		JudgeEnabled:     strings.TrimSpace(getenv(judgeModelURLSetting)) != "",
	}
	if err := validateGatePersons(in.Persons, in.DirectoryAccount); err != nil {
		return GateInputs{}, err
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
		in.APIAccounts[entry.caller] = append(in.APIAccounts[entry.caller], accountName(entry.account))
	}
	appRepositories, err := scopeAppRepositories(accounts, "BROKER_GITHUB_APP_REPOSITORIES", getenv("BROKER_GITHUB_APP_REPOSITORIES"))
	if err != nil {
		return GateInputs{}, err
	}
	operations, err := parseAppOperations("BROKER_GITHUB_APP_OPERATIONS", getenv("BROKER_GITHUB_APP_OPERATIONS"))
	if err != nil {
		return GateInputs{}, err
	}
	if in.Owners, err = LoadOwnerTable(getenv); err != nil {
		return GateInputs{}, err
	}
	in.Legacy = legacyGitHubInputs(operations, appRepositories, in.Configuration)
	return in, nil
}

// StoreOpenConfig keeps backend credentials and budgets out of the policy-input read.
func (in GateInputs) StoreOpenConfig(getenv func(string) string) (secretstore.Config, error) {
	return openStoreSettings(getenv, in.Secrets)
}

func LoadOwnerTable(getenv func(string) string) (map[string]string, error) {
	path := getenv(gateOwnersSetting)
	if path == "" {
		return nil, fmt.Errorf("%w: set the path to the approved owner table", ErrGateOwnerTableUnavailable)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ownerTableError(err)
	}
	defer file.Close()

	dec := jsontext.NewDecoder(file)
	if open, err := dec.ReadToken(); err != nil || open.Kind() != '{' {
		return nil, ownerTableError(err)
	}
	owners := make(map[string]string)
	for dec.PeekKind() == '"' {
		name, err := dec.ReadToken()
		if err != nil {
			return nil, ownerTableError(err)
		}
		key := name.String()
		value, err := dec.ReadToken()
		if err != nil || value.Kind() != '"' {
			return nil, ownerTableError(err)
		}
		owners[key] = value.String()
	}
	if close, err := dec.ReadToken(); err != nil || close.Kind() != '}' {
		return nil, ownerTableError(err)
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, ownerTableError(err)
	}
	return owners, nil
}

func ownerTableError(err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return fmt.Errorf("%w: cannot read the file: %s", ErrGateOwnerTableUnavailable, fileerr.Class(pathErr))
	}
	return ErrGateOwnerTableInvalid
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

func validateGatePersons(persons, directoryAccount string) error {
	switch persons {
	case "":
		return ErrGatePersonsUnset
	case "records":
		if directoryAccount != "" {
			return errors.New("records persons source may not be used with BROKER_DIRECTORY_ACCOUNT set")
		}
		return nil
	default:
		if policy.ValidGroupOwner(persons) {
			return nil
		}
		return fmt.Errorf("BROKER_POLICY_GATE_PERSONS must name group:<email> or records, got %q", persons)
	}
}
