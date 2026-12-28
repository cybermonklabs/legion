package api_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/backends"
)

const (
	gcpKeyName = "projects/example-project/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"
	awsKeyARN  = "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"
)

type storeEnv struct {
	prefix        string
	env           map[string]string
	keyField, key string
}

var storeEnvs = map[string]storeEnv{
	"aws":    {policytest.Prefix, map[string]string{"BROKER_SECRETS_KMS_KEY_ARN": awsKeyARN}, "kms_key_arn", awsKeyARN},
	"gcp":    {"projects/000000000000/secrets/agent-secrets-", map[string]string{"BROKER_SECRETS_KMS_KEY_NAME": gcpKeyName}, "kms_key_name", gcpKeyName},
	"memory": {policytest.Prefix, map[string]string{"BROKER_MEMORY_SECRETS_FILE": "memory-secrets.json"}, "memory_secrets_file", "memory-secrets.json"},
	"onepassword": {"cipher-", map[string]string{
		"BROKER_ONEPASSWORD_VAULT":          onePasswordVault,
		"BROKER_ONEPASSWORD_TOKEN_FILE":     "/run/agent-secrets/onepassword-token",
		"BROKER_ONEPASSWORD_DAILY_REQUESTS": "900",
	}, "onepassword_vault", onePasswordVault},
}

const onePasswordVault = "vault0000000000000000000aa"

func storeDeps(t *testing.T, id string) api.Deps {
	t.Helper()
	e, ok := storeEnvs[id]
	if !ok {
		t.Fatalf("UNKNOWN: no settings environment for the store %s; add one to storeEnvs", id)
	}
	for _, b := range backends.All() {
		if b.ID() != id {
			continue
		}
		cfg, err := b.ParseConfig(e.prefix, func(name string) string { return e.env[name] })
		if err != nil {
			t.Fatalf("%s: ParseConfig: %v", id, err)
		}
		return api.Deps{SecretsStore: b.Name(), SecretsPrefix: cfg.Prefix(), SettingsFields: cfg.Settings()}
	}
	t.Fatalf("the registry holds no store %s", id)
	return api.Deps{}
}

func awsSettings(t *testing.T) map[string]string {
	t.Helper()
	return storeDeps(t, "aws").SettingsFields
}
