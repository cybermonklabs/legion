// Package none is the secret store of a broker that runs only as the auth service, as the
// one-machine setup's does: it holds no secret. It lists none under any prefix, so the broker's
// policy loads empty; it answers a read or a lookup of any named secret as absent
// (secretstore.ErrNotFound), in words that name BROKER_SECRETS_STORE=none; agent-secrets opens no
// writer on it; and it is no development store, so every production start check stays on.
package none

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const Name = "none"

const keepsNoSecrets = "BROKER_SECRETS_STORE=" + Name + ": the auth service on this machine keeps no secrets"

func refused(call, id string) error {
	return secretstore.NotFound(fmt.Errorf("%s %s: %s", call, id, keepsNoSecrets))
}

type Store struct{}

var _ secretstore.Store = Store{}

func (Store) Read(_ context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	return "", refused("read", source)
}

func (Store) List(context.Context, string, secretstore.ReadOptions) ([]secretstore.Listing, error) {
	return nil, nil
}

func (Store) Describe(_ context.Context, id string, _ secretstore.ReadOptions) (secretstore.Listing, error) {
	return secretstore.Listing{}, refused("describe", id)
}

// ValidName takes every name, so a session that asks for a secret is told it is absent, in the
// store's words, rather than that its name is malformed.
func (Store) ValidName(string) error { return nil }

func (Store) ListLag() time.Duration { return 0 }

type Backend struct{}

var (
	_ secretstore.Backend = Backend{}
	_ secretstore.Empty   = Backend{}
)

func (Backend) Name() string                  { return Name }
func (Backend) ID() string                    { return "none" }
func (Backend) ServiceSDKs() []string         { return nil }
func (Backend) Development() bool             { return false }
func (Backend) RereadBudget() ratelimit.Limit { return secretstore.DefaultRereadBudget }
func (Backend) Variables() []string           { return nil }
func (Backend) OpenVariables() []string       { return nil }
func (Backend) HoldsNoSecret()                {}

// SettingsFields is the none store's own fields of GET /v1/settings: it has none, since it holds
// no secret and names nothing a secret lives in.
type SettingsFields struct{}

type config struct{ prefix string }

func (c config) Store() string                           { return Name }
func (c config) Prefix() string                          { return c.prefix }
func (c config) KeySelection() string                    { return "" }
func (c config) Settings() map[string]string             { return settingsfields.Of(SettingsFields{}) }
func (c config) SecondPrefix() string                    { return "" }
func (c config) SourcePrefixes() (prefix, second string) { return c.prefix, "" }

func (Backend) ParseConfig(prefix string, getenv func(string) string) (secretstore.Config, error) {
	if getenv(secretstore.SecondPrefixVariable) != "" {
		return nil, fmt.Errorf("%s is not read with BROKER_SECRETS_STORE=%s: the store holds no secret, so no grant's source moves to another prefix; unset it", secretstore.SecondPrefixVariable, Name)
	}
	return config{prefix: prefix}, nil
}

func (Backend) ParseOpen(cfg secretstore.Config, _ func(string) string) (secretstore.Config, error) {
	return cfg, nil
}

func (Backend) OpenStore(context.Context, secretstore.Config, secretstore.OpenEnv) (secretstore.Opened, error) {
	return secretstore.Opened{Store: Store{}, Credentials: "none, since it holds no secret"}, nil
}

func (Backend) Kind() string { return "no secret store" }

func (Backend) Place(secretstore.Settings) string { return "" }

func (Backend) OpenWriter(context.Context, secretstore.Settings, secretstore.WriterOptions) (secretstore.Writer, error) {
	return nil, errors.New(keepsNoSecrets + ", so agent-secrets writes no secret there")
}

func (Backend) HelpRows() []secretstore.HelpRow { return nil }

func (Backend) ProfileHint() (secretstore.ProfileHint, bool) { return secretstore.ProfileHint{}, false }
