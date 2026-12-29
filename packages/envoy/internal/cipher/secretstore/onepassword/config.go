package onepassword

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/settingsfields"
)

// BROKER_ONEPASSWORD_VAULT: with onepassword, the id of the 1Password vault whose items are the
// agent secrets (26 lowercase letters and digits, as `op vault list` prints it); required with
// that store and refused with any other. Each secret is an API Credential item there, titled
// BROKER_SECRETS_PREFIX and its name, its value the credential field, and its tags the fields of
// its section titled cipher.
const vaultVariable = "BROKER_ONEPASSWORD_VAULT"

// BROKER_ONEPASSWORD_TOKEN_FILE: with onepassword, the file holding the token of the 1Password
// service account the broker reads the vault with, read once at boot; required with that store and
// refused with any other. The broker only reads, so the account needs only read access to the
// vault. It locates a credential, so it is no policy setting: the store reads it at its open
// (Backend.ParseOpen), and neither the policy parse nor a settings file names it.
const tokenFileVariable = "BROKER_ONEPASSWORD_TOKEN_FILE"

// BROKER_ONEPASSWORD_DAILY_REQUESTS: with onepassword, how many 1Password requests the whole
// deployment, every replica together, may make in a moving 24 hours; required with that store
// and refused with any other, with no default, since the account's type and the other service
// accounts that share its daily limit decide it (an Individual or Families account gives all its
// service accounts 1,000 together). Metadata holds below the ceiling, answering its last
// result (Budget). Value reads may spend the reserve, but at the whole ceiling an
// uncached read returns ErrBudgetSpent before calling 1Password.
//
// What the window counts, exactly: the requests of the current hour and of the 24 hours before
// it, by the hour, so the oldest hour counted is partly older than a day. The count can therefore
// hold requests up to an hour older than 24 hours, and never lets one go before it is a day old
// (Budget). Set the number for the day a request may be counted in twice at the edge, not for
// exactly 24 hours of them. It is a runtime budget, so it is no policy setting: the store reads it
// at its open (Backend.ParseOpen), as it does the token file.
const dailyRequestsVariable = "BROKER_ONEPASSWORD_DAILY_REQUESTS"

const (
	minDailyRequests = 10
	maxDailyRequests = 1000000
)

var vaultPattern = regexp.MustCompile(`^[a-z0-9]{26}$`)

var prefixPattern = regexp.MustCompile(`^[a-z0-9-]*-$`)

const maxPrefixLength = 64

// SettingsFields is the 1Password store's own fields of GET /v1/settings.
type SettingsFields struct {
	// With onepassword, the id of the vault whose items are the agent secrets, which agent-secrets
	// writes; absent otherwise.
	Vault string `json:"onepassword_vault,omitempty"`
}

type config struct {
	prefix, vault, tokenFile string
	dailyRequests            int
}

func (c config) Store() string  { return Name }
func (c config) Prefix() string { return c.prefix }

func (c config) SecondPrefix() string { return "" }

func (c config) KeySelection() string { return c.vault }

func (c config) SourcePrefixes() (prefix, second string) { return "", "" }

func (c config) Settings() map[string]string {
	return settingsfields.Of(SettingsFields{Vault: c.vault})
}

func (Backend) ParseConfig(prefix string, getenv func(string) string) (secretstore.Config, error) {
	vault := getenv(vaultVariable)
	if vault == "" {
		return nil, fmt.Errorf("%s is required with BROKER_SECRETS_STORE=%s", vaultVariable, Name)
	}
	if !vaultPattern.MatchString(vault) {
		return nil, fmt.Errorf("%s must be a 1Password vault id, 26 lowercase letters and digits, got %q", vaultVariable, vault)
	}
	if getenv(secretstore.SecondPrefixVariable) != "" {
		return nil, secondPrefixRefusal()
	}
	if !prefixPattern.MatchString(prefix) || len(prefix) > maxPrefixLength {
		return nil, fmt.Errorf("BROKER_SECRETS_PREFIX must be a 1Password title prefix of lowercase letters, digits and hyphens ending in -, at most %d bytes, such as cipher-, got %q", maxPrefixLength, prefix)
	}
	return config{prefix: prefix, vault: vault}, nil
}

func (Backend) ParseOpen(cfg secretstore.Config, getenv func(string) string) (secretstore.Config, error) {
	c := cfg.(config)
	tokenFile, daily := getenv(tokenFileVariable), getenv(dailyRequestsVariable)
	if tokenFile == "" {
		return nil, fmt.Errorf("%s is required with BROKER_SECRETS_STORE=%s", tokenFileVariable, Name)
	}
	if daily == "" {
		return nil, fmt.Errorf("%s is required with BROKER_SECRETS_STORE=%s: the account's type and its other service accounts decide it", dailyRequestsVariable, Name)
	}
	requests, err := strconv.Atoi(daily)
	if err != nil || requests < minDailyRequests || requests > maxDailyRequests {
		return nil, fmt.Errorf("%s must be a whole number from %d to %d, got %q", dailyRequestsVariable, minDailyRequests, maxDailyRequests, daily)
	}
	c.tokenFile, c.dailyRequests = tokenFile, requests
	return c, nil
}

func secondPrefixRefusal() error {
	return fmt.Errorf("%s is not read with BROKER_SECRETS_STORE=%s: a 1Password source names the vault and the item's id, never its title, so a move to another title prefix keeps every grant's source and needs no second prefix, and a move to another vault gives each item a new id that no prefix carries; unset it", secretstore.SecondPrefixVariable, Name)
}
