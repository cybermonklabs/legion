package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

const mintedDestination = "BROKER_PROXY_PRIVATE_UPSTREAM=dispatch.test=http://10.0.0.5:8766"

const dpopKeyLine = "broker: the proxy's DPoP key"

func mintedProfiles(hosts string, names []string) string {
	var profiles []string
	for _, name := range names {
		profiles = append(profiles, `{"name": "`+name+`", "proxy": {"hosts": [`+hosts+`], "headers": ["Authorization"],
	"allow": [{"method": "POST", "pathPrefix": "/api/v1/"}], "kind": "dpop"}}`)
	}
	return `{"profiles": [` + strings.Join(profiles, ", ") + `]}`
}

func TestTheBootHoldsEveryDPoPBlockToItsOwnDestinationsHost(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	wildcard := `[{"name": "wildcard", "hosts": ["*.test"], "ways": ["swap"]}]`
	for _, c := range []struct {
		name, profiles, says string
		upstream             []string
	}{
		{"a dpop block of a *. name", mintedProfiles(`"*.test"`, []string{"FIRST_TOKEN"}), "one exact host", []string{mintedDestination}},
		{"a dpop block of two hosts", mintedProfiles(`"dispatch.test", "other.test"`, []string{"FIRST_TOKEN"}), "one exact host", []string{mintedDestination}},
		{"no private destination", mintedProfiles(`"dispatch.test"`, []string{"FIRST_TOKEN"}), "BROKER_PROXY_PRIVATE_UPSTREAM is unset", nil},
		{"a destination of another host", mintedProfiles(`"dispatch.test"`, []string{"FIRST_TOKEN"}), "binds dispatch.test, which no entry of BROKER_PROXY_PRIVATE_UPSTREAM names", []string{"BROKER_PROXY_PRIVATE_UPSTREAM=other.test=http://10.0.0.5:8766"}},
		{"a second destination no dpop block binds", mintedProfiles(`"dispatch.test"`, []string{"FIRST_TOKEN"}), "names the host results.test", []string{mintedDestination + " results.test=http://10.0.0.6:8766"}},
		{"a kind over the host", withKinds(mintedProfiles(`"dispatch.test"`, []string{"FIRST_TOKEN"}), wildcard), "the kind wildcard of BROKER_PROFILES_FILE binds dispatch.test", []string{mintedDestination}},
		{"a destination no dpop block binds", `{"kinds": [{"name": "example", "hosts": ["api.example.com"], "ways": ["swap"]}], "profiles": []}`, "names the host dispatch.test", []string{mintedDestination}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := runRefusedBroker(t, binary, append(append(airlockEnv(t),
				"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
				"BROKER_PUBLIC_URL=https://secrets.internal.example",
				"BROKER_PROFILES_FILE="+profilesFile(t, c.profiles),
			), c.upstream...)...)
			if !strings.Contains(out, c.says) {
				t.Fatalf("the broker with %s was refused, but its output does not name %q: %s", c.name, c.says, out)
			}
		})
	}
}

func TestTheBootTakesDPoPBlocksOfTheDestinationsHost(t *testing.T) {
	t.Parallel()
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{Env: append(airlockEnv(t),
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
		"BROKER_PROFILES_FILE="+profilesFile(t, mintedProfiles(`"dispatch.test"`, []string{"FIRST_TOKEN", "SECOND_TOKEN"})),
		mintedDestination,
	)})
	requireHealthy(t, broker.Addr)
	record := broker.AwaitRecord(t, dpopKeyLine, nil)
	if thumbprint, _ := record["thumbprint"].(string); len(thumbprint) != 43 {
		t.Fatalf("the DPoP key line %v names no RFC 7638 thumbprint (43 base64url characters)", record)
	}
	for field := range record {
		if field == "d" || field == "key" || field == "private_key" {
			t.Fatalf("the DPoP key line %v writes the key's private part", record)
		}
	}
}
