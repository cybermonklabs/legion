//go:build unix

package main

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
)

const natsBoundElsewhereAccount = "nats:auth"

func TestTheNATSAuthServiceAdmitsABoundTokenOnlyWhenItsBindingNamesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		binding  string
		admitted bool
		readers  string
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
			database := storetest.URL(t)
			env := append(exchangeEnv(t, database, cluster, github, longAccessSeconds), calloutSeedEnv(t, keys)...)
			env = append(env, "BROKER_NATS_URLS="+hub)
			if row.binding != "" {
				env = append(env, "BROKER_EXCHANGE_INTROSPECTORS="+row.binding)
			}
			binary, giveUp := brokerGivingUp(t)
			broker := startBroker(t, brokerOptions{Binary: binary, Env: append(env, giveUp)})
			broker.Await(t, "token exchange")
			broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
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

			word := url.Values{"token": {token}, oauthwire.FormPath: {oauthwire.FormPathStored}, oauthwire.FormServes: {oauthwire.FormServesLegacy}}
			status, answer := live.post(t, live.plain, "/v1/oauth/introspect", word, accountToken(t, cluster, clusterKey, listenerAccount))
			if status != http.StatusOK || answer["envoy_stored_path"] != "legacy" || answer["envoy_path_problem"] != nil {
				t.Fatalf("the listener that the binding names and that would serve the session is told %d %v, want the path legacy, whether the hub takes the token or not", status, answer)
			}

			if _, err := connectToBroker(t, database).Exec(t.Context(), `alter table oauth_session_bindings rename to oauth_session_bindings_away`); err != nil {
				t.Fatal(err)
			}
			if status, answer := live.introspect(t, token, accountToken(t, cluster, clusterKey, listenerAccount)); status < http.StatusInternalServerError {
				t.Fatalf("the listener's introspection without the table of the holders = %d %v, want it to fail, or the sign-in below shows nothing about that read", status, answer)
			}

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
