package memory

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// BROKER_MEMORY_SECRETS_FILE: with BROKER_SECRETS_STORE=memory, the JSON file the broker reads the
// agent secrets from, {"secrets": [{"name", "tags", "value", "off_key", "created_at",
// "deleted_at"}, ...]}, which it follows, so an edit is a write it serves at the next read. Local
// development and tests alone: memory is the one development store.
const fileVariable = "BROKER_MEMORY_SECRETS_FILE"

// SettingsFields is the memory store's own fields of GET /v1/settings.
type SettingsFields struct {
	// With memory, the path of the JSON file BROKER_MEMORY_SECRETS_FILE names, which the broker
	// follows and agent-secrets writes; absent otherwise.
	File string `json:"memory_secrets_file,omitempty"`
}

// Backend is the memory store's registry entry. It is the one development store (Development):
// cipherd takes its local-only settings with it alone, and the second prefix it reads
// (ParseConfig) is for local runs and tests too.
type Backend struct{}

func (Backend) Name() string                  { return Name }
func (Backend) ID() string                    { return "memory" }
func (Backend) ServiceSDKs() []string         { return nil }
func (Backend) Development() bool             { return true }
func (Backend) RereadBudget() ratelimit.Limit { return secretstore.DefaultRereadBudget }
func (Backend) Variables() []string           { return []string{fileVariable} }

// OpenVariables are none, and ParseOpen answers cfg: the file the store opens is a policy setting
// (Variables), which locates values and names no credential.
func (Backend) OpenVariables() []string { return nil }
func (Backend) ParseOpen(cfg secretstore.Config, _ func(string) string) (secretstore.Config, error) {
	return cfg, nil
}

// config is the memory store's configuration: the prefix, the second prefix a rehearsed move
// leaves or reaches ("" for none), and the file.
type config struct{ prefix, second, file string }

func (c config) Store() string        { return Name }
func (c config) Prefix() string       { return c.prefix }
func (c config) SecondPrefix() string { return c.second }

// KeySelection is none: the memory store has no key of its own, and its file's path locates
// values rather than selecting a key.
func (c config) KeySelection() string { return "" }

// SourcePrefixes are the two prefixes behind the store's lead (Source), memory:<prefix>, second ""
// when no second prefix is read: a memory source's name begins after memory:, whatever a prefix
// spells.
func (c config) SourcePrefixes() (prefix, second string) {
	prefix = Source(c.prefix)
	if c.second != "" {
		second = Source(c.second)
	}
	return prefix, second
}

func (c config) Settings() map[string]string {
	return settingsfields.Of(SettingsFields{File: c.file})
}

// ParseConfig reads BROKER_MEMORY_SECRETS_FILE, which the memory store requires, and
// BROKER_SECRETS_SECOND_PREFIX (secretstore.SecondPrefixVariable) as given, since a memory source
// is the secret's name behind memory: (Source), which a move to another prefix keeps but for the
// prefix. It reads one for local runs and tests alone, as every setting of the development store
// is (Development), so that a test can rehearse a deployment's move on Secret Manager; the memory
// store has no prefix form to hold it to, and config.Load holds it to what any two prefixes keep.
func (Backend) ParseConfig(prefix string, getenv func(string) string) (secretstore.Config, error) {
	path := getenv(fileVariable)
	if path == "" {
		return nil, errors.New(fileVariable + " is required with BROKER_SECRETS_STORE=" + Name)
	}
	return config{prefix: prefix, second: getenv(secretstore.SecondPrefixVariable), file: path}, nil
}

// OpenStore opens the file cfg names (Open), and the writer the broker writes it with (NewWriter).
func (Backend) OpenStore(_ context.Context, cfg secretstore.Config, _ secretstore.OpenEnv) (secretstore.Opened, error) {
	store, err := Open(cfg.(config).file)
	if err != nil {
		return secretstore.Opened{}, err
	}
	return secretstore.Opened{Store: store, Credentials: "memory secrets file", Writer: NewWriter(store, cfg.(config).prefix)}, nil
}
