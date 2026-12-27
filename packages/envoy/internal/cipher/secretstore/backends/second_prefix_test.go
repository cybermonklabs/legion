package backends_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
)

type secondPrefixRow struct {
	prefix    string
	env       map[string]string
	second    string
	refuses   bool
	malformed string
}

var secondPrefixRows = map[string]secondPrefixRow{
	"aws": {
		prefix:  "example/agent-secrets/",
		env:     map[string]string{"BROKER_SECRETS_KMS_KEY_ARN": "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"},
		second:  "example/old-agent-secrets/",
		refuses: true,
	},
	"gcp": {
		prefix:    "projects/000000000000/secrets/agent-secrets-",
		env:       map[string]string{"BROKER_SECRETS_KMS_KEY_NAME": "projects/example/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"},
		second:    "projects/000000000000/secrets/old-agent-secrets-",
		malformed: "projects/example-project/secrets/old-agent-secrets-",
	},
	"memory": {
		prefix: "example/agent-secrets/",
		env:    map[string]string{"BROKER_MEMORY_SECRETS_FILE": "/run/agent-secrets/memory-secrets.json"},
		second: "example/old-agent-secrets/",
	},
	"none": {
		prefix:  "none/",
		second:  "old-none/",
		refuses: true,
	},
	"onepassword": {
		prefix: "cipher-",
		env: map[string]string{
			"BROKER_ONEPASSWORD_VAULT":          "vault0000000000000000000aa",
			"BROKER_ONEPASSWORD_TOKEN_FILE":     "/run/agent-secrets/onepassword-token",
			"BROKER_ONEPASSWORD_DAILY_REQUESTS": "900",
		},
		second:  "old-cipher-",
		refuses: true,
	},
}

// If this test fails because it is brittle, delete it.
func TestEachStoreTakesAStandOnTheSecondPrefix(t *testing.T) {
	stores := backends.All()
	if len(stores) == 0 {
		t.Fatal("UNKNOWN: the registry holds no store, so no stand was read")
	}
	for _, b := range stores {
		t.Run(b.ID(), func(t *testing.T) {
			row, ok := secondPrefixRows[b.ID()]
			if !ok {
				t.Fatalf("store %s has no row in secondPrefixRows: say whether it reads %s (answering it as Config.SecondPrefix) or refuses it", b.ID(), secretstore.SecondPrefixVariable)
			}
			getenv := func(second string) func(string) string {
				return func(name string) string {
					if name == secretstore.SecondPrefixVariable {
						return second
					}
					return row.env[name]
				}
			}
			base, err := b.ParseConfig(row.prefix, getenv(""))
			if err != nil {
				t.Fatalf("ParseConfig with no second prefix = %v; want the row's configuration accepted", err)
			}
			if got := base.SecondPrefix(); got != "" {
				t.Fatalf("SecondPrefix with the variable unset = %q, want none", got)
			}
			if _, second := base.SourcePrefixes(); second != "" {
				t.Fatalf("SourcePrefixes with the variable unset answers the second source prefix %q, want none", second)
			}
			cfg, err := b.ParseConfig(row.prefix, getenv(row.second))
			switch {
			case err != nil && !strings.Contains(err.Error(), secretstore.SecondPrefixVariable):
				t.Fatalf("ParseConfig with %s=%s = %v; a refusal must name the variable", secretstore.SecondPrefixVariable, row.second, err)
			case err != nil && !row.refuses:
				t.Fatalf("ParseConfig with %s=%s refused it (%v); its row says the store reads one", secretstore.SecondPrefixVariable, row.second, err)
			case err != nil:
				return
			case row.refuses:
				t.Fatalf("ParseConfig with %s=%s accepted it, answering %q; its row says the store refuses every one", secretstore.SecondPrefixVariable, row.second, cfg.SecondPrefix())
			case cfg.SecondPrefix() != row.second:
				t.Fatalf("ParseConfig with %s=%s accepted it and answers %q: the store neither refuses the variable nor reads it", secretstore.SecondPrefixVariable, row.second, cfg.SecondPrefix())
			}
			if prefix, second := cfg.SourcePrefixes(); prefix == "" || second == "" || prefix == second {
				t.Fatalf("SourcePrefixes = %q, %q; a store that reads %s answers both prefixes in its sources' form, and two of them", prefix, second, secretstore.SecondPrefixVariable)
			}
			if row.malformed == "" {
				return
			}
			if _, err := b.ParseConfig(row.prefix, getenv(row.malformed)); err == nil || !strings.Contains(err.Error(), secretstore.SecondPrefixVariable) {
				t.Fatalf("ParseConfig with %s=%s, of another form than the store's = %v; want a refusal naming the variable", secretstore.SecondPrefixVariable, row.malformed, err)
			}
		})
	}
}
