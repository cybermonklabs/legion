// Package logintest gives the settings of a login to the code that reads them in the program, so that a test
// finds a setup with which the program does not start.
package logintest

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/config"
)

// Refusal is what that code says of env, the settings of one copy, and nil where it takes them. It reads them as
// the broker does, and it adds what only the broker needs. It says nothing of two kinds of settings: the broker
// does not read those that start with ENVOY_LOGIN_, and BROKER_NATS_PROGRAM_RECORDS_FILE is left out, since the
// file that it names is not here. Files with new seeds take the place of the three that env names.
func Refusal(t testing.TB, env map[string]string) error {
	t.Helper()
	dir, settings := t.TempDir(), maps.Clone(env)
	delete(settings, "BROKER_NATS_PROGRAM_RECORDS_FILE")
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for setting, create := range map[string]func() (nkeys.KeyPair, error){
		"BROKER_NATS_SEED_FILE":        nkeys.CreateUser,
		"BROKER_NATS_ISSUER_SEED_FILE": nkeys.CreateAccount,
		"BROKER_NATS_XKEY_SEED_FILE":   nkeys.CreateCurveKeys,
	} {
		if settings[setting] == "" {
			continue
		}
		pair, err := create()
		if err != nil {
			t.Fatal(err)
		}
		seed, err := pair.Seed()
		if err != nil {
			t.Fatal(err)
		}
		settings[setting] = write(setting, seed)
	}
	maps.Copy(settings, map[string]string{
		"BROKER_DATABASE_URL":              "postgres://example@db.example.invalid/example",
		"BROKER_PUBLIC_URL":                "https://cipher.example.invalid",
		"BROKER_SECRETS_PREFIX":            "example/agent-secrets/",
		"BROKER_SECRETS_KMS_KEY_ARN":       "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
		"BROKER_SIGNIN_ISSUER":             "https://accounts.example.invalid",
		"BROKER_SIGNIN_CLIENT_ID":          "example-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": write("client-secret", []byte("example")),
		"BROKER_SIGNIN_DOMAIN":             "example.com",
	})
	_, err := config.Load(func(name string) string { return settings[name] })
	return err
}
