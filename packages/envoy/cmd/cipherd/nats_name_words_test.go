//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

// TestTheBrokerRefusesAWriterWithoutSelectionTTLOnlyWithItsSetting drives the REAL compiled broker
// as the auth service of an in-process hub, with a listener entry in BROKER_NATS_SERVICES, whose
// grant writes the session consumers' selection bucket: with BROKER_NATS_REQUIRE_SELECTION_TTL
// unset, the listener's token connection is admitted under a client name of its build alone, as
// every build before selection-ttl names itself; with it true, that connection is refused, and the
// same token's connection under a name holding selection-ttl after its build is admitted. Fails if
// the broker does not take the setting to its auth service, or refuses whatever the setting says.
func TestTheBrokerRefusesAWriterWithoutSelectionTTLOnlyWithItsSetting(t *testing.T) {
	t.Parallel()
	const (
		natsAudience    = "envoy-nats"
		listenerAccount = "system:serviceaccount:example-ns:example-listener"
		unmarked        = "envoy-listener legion@0123456789ab"
		marked          = unmarked + " selection-ttl"
	)
	for _, row := range []struct {
		name    string
		setting []string
		// unmarkedAdmitted is whether the connection named for its build alone is admitted; the
		// one whose name holds selection-ttl is admitted in every row.
		unmarkedAdmitted bool
	}{
		{"the setting unset", nil, true},
		{"the setting true", []string{"BROKER_NATS_REQUIRE_SELECTION_TTL=true"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issuer := oidctest.New(t)
			signer := issuer.PublishKey(t, "signing-key")
			memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
			if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
				t.Fatal(err)
			}
			keys := testnats.NewCalloutKeys(t)
			hub := testnats.StartWithCallout(t, keys)
			broker := startBroker(t, brokerOptions{Env: append(append(calloutSeedEnv(t, keys),
				"BROKER_DATABASE_URL="+storetest.URL(t),
				"BROKER_LISTEN_ADDR=127.0.0.1:0",
				"BROKER_PUBLIC_URL=http://127.0.0.1:0",
				"BROKER_SECRETS_STORE=memory",
				"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
				"BROKER_K8S_OIDC_ISSUER="+issuer.URL(),
				"BROKER_K8S_OIDC_AUDIENCE=example-broker-pod",
				"BROKER_NATS_URLS="+hub,
				"BROKER_NATS_SERVICES=listener/example-hub/*="+listenerAccount,
				"BROKER_NATS_K8S_AUDIENCE="+natsAudience,
			), row.setting...)})
			broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)

			// connect opens one connection of the listener's token under the client name name, and
			// closes it once the hub has answered.
			connect := func(name string) error {
				claims := issuer.Claims(listenerAccount, natsAudience)
				now := time.Now()
				claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
				nc, err := nats.Connect(hub, nats.Name(name), nats.UserInfo(natscred.ServiceUser, issuer.Mint(t, signer, claims)),
					nats.NoReconnect(), nats.Timeout(5*time.Second))
				if err == nil {
					nc.Close()
				}
				return err
			}
			switch err := connect(unmarked); {
			case row.unmarkedAdmitted && err != nil:
				t.Fatalf("the hub refused the listener named %q with %s: %v", unmarked, row.name, err)
			case !row.unmarkedAdmitted && !errors.Is(err, nats.ErrAuthorization):
				t.Fatalf("the listener named %q was answered %v with %s; want the hub's authorization refusal", unmarked, err, row.name)
			}
			if err := connect(marked); err != nil {
				t.Fatalf("the hub refused the listener named %q with %s: %v", marked, row.name, err)
			}
		})
	}
}
