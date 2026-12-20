package config

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// BROKER_GITHUB_FRESH_LIMIT is a Go duration from 0 to 10 minutes: unset or blank it is 0, the
// reader observing only, and as given otherwise. A negative duration, one past 10 minutes and a
// value that is no duration are each refused at start, naming the setting.
func TestFreshLimitSettingBounds(t *testing.T) {
	for raw, want := range map[string]time.Duration{
		"":      0,
		"   ":   0,
		"0":     0,
		"0s":    0,
		"2m":    2 * time.Minute,
		" 10m ": 10 * time.Minute,
		"90s":   90 * time.Second,
	} {
		e := validEnv()
		e["BROKER_GITHUB_FRESH_LIMIT"] = raw
		cfg, err := Load(env(e))
		require.NoError(t, err, "BROKER_GITHUB_FRESH_LIMIT=%q", raw)
		require.Equal(t, want, cfg.GitHubEvents.FreshLimit, "BROKER_GITHUB_FRESH_LIMIT=%q", raw)
	}
	for _, raw := range []string{"10m1s", "1h", "-1s", "-1m", "5", "five minutes", "5m garbage"} {
		e := validEnv()
		e["BROKER_GITHUB_FRESH_LIMIT"] = raw
		_, err := Load(env(e))
		require.ErrorContains(t, err, "BROKER_GITHUB_FRESH_LIMIT", "BROKER_GITHUB_FRESH_LIMIT=%q", raw)
		require.ErrorContains(t, err, "between 0 and 10m0s", "BROKER_GITHUB_FRESH_LIMIT=%q", raw)
	}
}

// BROKER_CIPHER_NATS_TOKEN_FILE is the projected token of the broker's own NATS client, read with
// its surrounding space trimmed; unset, the broker runs no event reader, which is cipherd's state
// until the broker cutover gives it a cipher entry. The client dials the hub the NATS auth service
// answers, so the file named without BROKER_NATS_URLS is refused at start, naming both settings and
// never the file's path.
func TestTheReaderTokenFileNeedsTheHub(t *testing.T) {
	user, account, curve, _ := natsSeeds(t)
	const path = "/var/run/secrets/cipher-nats/token"
	withHub := func() map[string]string {
		e := validEnv()
		e["BROKER_NATS_URLS"] = "nats://hub-a:4222"
		e["BROKER_NATS_SEED_FILE"], e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"] = user, account, curve
		e["BROKER_NATS_SERVICES"] = "listener/dev-stack/*=system:serviceaccount:example-ns:example-listener"
		return e
	}

	e := withHub()
	e["BROKER_CIPHER_NATS_TOKEN_FILE"] = "  " + path + "\n"
	cfg, err := Load(env(e))
	require.NoError(t, err)
	require.Equal(t, path, cfg.GitHubEvents.TokenFile)

	cfg, err = Load(env(withHub()))
	require.NoError(t, err)
	require.Empty(t, cfg.GitHubEvents.TokenFile, "a broker given no token file runs no reader")

	e = validEnv()
	e["BROKER_CIPHER_NATS_TOKEN_FILE"] = path
	_, err = Load(env(e))
	require.ErrorContains(t, err, "BROKER_CIPHER_NATS_TOKEN_FILE")
	require.ErrorContains(t, err, "BROKER_NATS_URLS")
	require.False(t, strings.Contains(err.Error(), path), "the refusal printed the file's path: %v", err)
}
