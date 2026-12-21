//go:build unix

// introspect_binding_nats_test.go drives BROKER_EXCHANGE_INTROSPECTORS through the NATS auth service
// of the REAL compiled broker, on a real Postgres and a real hub that sends every connection to the
// broker's auth callout: a session whose token its row binds to listed accounts alone is refused at
// the hub, one whose row's binding names the auth service (nats) is admitted, and one whose row is
// bound to nothing is admitted, as before the setting.
package main

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// natsBoundElsewhereAccount is the reader the NATS auth service introspects as, as the broker's
// refusal line names it.
const natsBoundElsewhereAccount = "nats:auth"

// TestTheNATSAuthServiceAdmitsABoundTokenOnlyWhenItsBindingNamesIt: three brokers, each the
// exchange broker of exchangeEnv with the NATS auth service on a hub of its own. podAccount's
// session trades for a token and connects to the hub with it, presenting its proof over the nonce
// the hub sends. Two Dispatches share one broker in the case the setting is for: a token bound to
// listenerAccount alone, the other Dispatch's, is refused at the hub, the refusal logged naming
// the auth service's reader and never the token; the same row bound to listenerAccount and nats is
// admitted; and a row bound to nothing is admitted, as every token was before the setting.
//
// Control: answer the auth service's introspection as listenerAccount, a reader the first row's
// binding names, and the first row fails, the bound token admitted at the hub; answer every bound
// token not live and the second row fails.
func TestTheNATSAuthServiceAdmitsABoundTokenOnlyWhenItsBindingNamesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		binding  string
		admitted bool
		// readers is how the boot's "introspection binding" line spells the row's readers, the
		// auth service as nats; "" for a row that binds nothing, whose boot logs no such line.
		readers string
	}{
		{"a row bound to listed accounts alone is refused at the hub", podAccount + "=" + listenerAccount, false, listenerAccount},
		{"a row whose binding names the auth service is admitted", podAccount + "=" + listenerAccount + ",nats", true, listenerAccount + " nats"},
		{"a row bound to nothing is admitted", "", true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster, github := oidctest.New(t), oidctest.New(t)
			clusterKey := cluster.PublishKey(t, "cluster-key")
			github.PublishKey(t, "github-key")
			keys := testnats.NewCalloutKeys(t)
			hub := testnats.StartWithCallout(t, keys)
			env := append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds), calloutSeedEnv(t, keys)...)
			env = append(env, "BROKER_NATS_URLS="+hub)
			if row.binding != "" {
				env = append(env, "BROKER_EXCHANGE_INTROSPECTORS="+row.binding)
			}
			broker := startBroker(t, brokerOptions{Env: env})
			broker.Await(t, "token exchange")
			broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
			// The boot says what it binds, the auth service spelled nats as the setting writes it.
			if row.readers == "" {
				broker.AwaitRecord(t, "introspection bindings", map[string]any{"entries": 0})
			} else {
				broker.AwaitRecord(t, "introspection bindings", map[string]any{"entries": 1})
				broker.AwaitRecord(t, "introspection binding", map[string]any{"account": podAccount, "introspectors": row.readers})
			}

			key := proofKey(t)
			live := newLiveBroker(broker.Addr, key)
			live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession, accountToken(t, cluster, clusterKey, registrarAccount))
			token := live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession))

			sign := func(nonce []byte) ([]byte, error) {
				proof, err := cipherclient.ConnectionProof(key, token, string(nonce))
				return []byte(proof), err
			}
			conn, err := nats.Connect(hub,
				nats.UserJWT(func() (string, error) { return "-", nil }, sign),
				nats.Token(token), nats.Timeout(10*time.Second), nats.NoReconnect())
			if err == nil {
				conn.Close()
			}
			switch {
			case row.admitted && err != nil:
				t.Fatalf("the session of %s's token, BROKER_EXCHANGE_INTROSPECTORS=%q, was refused at the hub: %v; want it admitted", podAccount, row.binding, err)
			case !row.admitted && err == nil:
				t.Fatalf("the session of %s's token, bound by BROKER_EXCHANGE_INTROSPECTORS=%q to %s alone, was admitted at the hub; want it refused, since the binding does not name the auth service", podAccount, row.binding, listenerAccount)
			case !row.admitted:
				if strings.Contains(broker.Log(), token) {
					t.Fatal("the broker's log holds the bound token itself")
				}
				broker.AwaitRecord(t, boundElsewhereMessage, map[string]any{
					"account": natsBoundElsewhereAccount,
					"bound":   "kubernetes:" + listenerAccount,
					"session": heldSession,
				})
			}
		})
	}
}
