//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// TestTheBrokerNarrowsATokenClientOnlyWithItsStreamsSetting drives the REAL compiled broker as the
// auth service of an in-process hub, with a topology entry in BROKER_NATS_SERVICES: with
// BROKER_NATS_STREAMS_OPERATOR_MADE unset, the topology service's token connection creates
// ENVOY_NOTIFICATIONS, as the topology's provisioning makes it while streams are not operator-made;
// with it true, the same create is the server's permissions violation and draws no answer. The
// topology service's grant (natsgrant.Topology) is the one a token client holds a stream create
// in: no serving grant, a listener's or Dispatch's, holds one to narrow. Fails if the broker
// narrows the answer whatever the setting says, or does not take the setting to its auth service.
func TestTheBrokerNarrowsATokenClientOnlyWithItsStreamsSetting(t *testing.T) {
	t.Parallel()
	const (
		natsAudience    = "envoy-nats"
		topologyAccount = "system:serviceaccount:example-ns:example-topology"
	)
	for _, row := range []struct {
		name    string
		setting []string
		created bool
	}{
		{"the setting unset", nil, true},
		{"the setting true", []string{"BROKER_NATS_STREAMS_OPERATOR_MADE=true"}, false},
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
				"BROKER_NATS_SERVICES=topology/-/*="+topologyAccount,
				"BROKER_NATS_K8S_AUDIENCE="+natsAudience,
			), row.setting...)})
			broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)

			claims := issuer.Claims(topologyAccount, natsAudience)
			now := time.Now()
			claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
			errs := make(chan error, 8)
			nc, err := nats.Connect(hub, nats.UserInfo(natscred.ServiceUser, issuer.Mint(t, signer, claims)), nats.CustomInboxPrefix(natsgrant.TopologyInbox),
				nats.NoReconnect(), nats.Timeout(5*time.Second),
				nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
					select {
					case errs <- err:
					default:
					}
				}))
			if err != nil {
				t.Fatalf("the hub refused the topology entry: %v", err)
			}
			t.Cleanup(nc.Close)
			create := "$JS.API.STREAM.CREATE." + bus.Stream
			answer, err := nc.Request(create, []byte(`{"name":"`+bus.Stream+`","subjects":["notifications.>"],"storage":"memory"}`), 5*time.Second)
			if row.created {
				if err != nil {
					t.Fatalf("the topology service's create of %s drew no answer with %s: %v", bus.Stream, row.name, err)
				}
				if strings.Contains(string(answer.Data), `"error"`) {
					t.Fatalf("the topology service's create of %s was refused with %s: %s", bus.Stream, row.name, answer.Data)
				}
				return
			}
			if err == nil {
				t.Fatalf("the topology service's create of %s was answered with %s: %s; want the server's permissions violation", bus.Stream, row.name, answer.Data)
			}
			select {
			case refused := <-errs:
				if !errors.Is(refused, nats.ErrPermissionViolation) || !strings.Contains(refused.Error(), create) {
					t.Fatalf("the topology service's connection was sent %v, want a permissions violation naming %s", refused, create)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("the server sent no permissions violation for %s", create)
			}
		})
	}
}
