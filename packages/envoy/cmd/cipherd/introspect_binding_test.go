// introspect_binding_test.go drives BROKER_EXCHANGE_INTROSPECTORS on the REAL compiled broker, on
// a real Postgres, against a local OpenID issuer standing in for the cluster's: a row bound to one
// listed account mints tokens that read back live to that account alone, and a row bound to none
// mints tokens that read back live to every listed account, as before the setting.
package main

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// boundElsewhereMessage is the line the broker logs when it answers a bound token not live to a
// listed account its row does not name.
const boundElsewhereMessage = "broker: introspection answered a token bound to other accounts as not live"

// TestTheBinaryAnswersABoundTokenLiveToItsIntrospectorsAlone: exchangeEnv's broker, with
// podAccount's row bound to listenerAccount alone. The two listed callers stand for two
// Dispatches sharing one broker: apiAccount, listed as dispatch, is the one the row does not name,
// and listenerAccount is the one it does. A token of podAccount's row reads back not live, and
// as {"active":false} whole, to apiAccount, and live, with its session and its person, to
// listenerAccount; the refusal is logged naming both accounts and the token's session and never
// the token. A token of readerAccount's row, which the setting binds to no account, reads back
// live to both callers, as every token did before the setting. The batch route holds each
// position to the same binding, and logs one refusal line for a call whatever the number of its
// positions so answered, counting them in positions.
//
// Control: take the comparison out of the introspection's check of the binding and the first
// row fails, the bound token read back live to apiAccount; answer every bound token not live and
// the second row fails. Call the batch provider with no reader and the batch row fails; log the
// refusal once per position and the batch row counts more than one new line.
func TestTheBinaryAnswersABoundTokenLiveToItsIntrospectorsAlone(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	otherDispatch := accountToken(t, cluster, clusterKey, apiAccount)
	ownDispatch := accountToken(t, cluster, clusterKey, listenerAccount)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)

	env := append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
		"BROKER_EXCHANGE_INTROSPECTORS="+podAccount+"="+listenerAccount)
	broker := startBroker(t, brokerOptions{Env: env})
	broker.Await(t, "token exchange")
	live := newLiveBroker(broker.Addr, proofKey(t))
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession, registrarToken)
	bound := live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession))
	unbound := live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, readerAccount, exchangeAudience, readerPodUID), ""))

	t.Run("a bound row's token reads back not live to a listed account its row does not name", func(t *testing.T) {
		status, body := live.introspect(t, bound, otherDispatch)
		if status != http.StatusOK || !reflect.DeepEqual(body, map[string]any{"active": false}) {
			t.Fatalf("introspection of %s's token by %s = %d %v, want 200 and {\"active\":false} whole: BROKER_EXCHANGE_INTROSPECTORS binds that row to %s alone", podAccount, apiAccount, status, body, listenerAccount)
		}
		if strings.Contains(broker.Log(), bound) {
			t.Fatal("the broker's log holds the bound token itself")
		}
		broker.AwaitRecord(t, boundElsewhereMessage, map[string]any{
			"account": "kubernetes:" + apiAccount,
			"bound":   "kubernetes:" + listenerAccount,
			"session": heldSession,
		})
	})

	t.Run("a bound row's token reads back live to the account its row names", func(t *testing.T) {
		status, body := live.introspect(t, bound, ownDispatch)
		if status != http.StatusOK || body["active"] != true || body["session"] != heldSession || body["person"] != person {
			t.Fatalf("introspection of %s's token by %s = %d %v, want 200, live, under the session %s acting for %s", podAccount, listenerAccount, status, body, heldSession, person)
		}
	})

	t.Run("an unbound row's token reads back live to every listed account", func(t *testing.T) {
		for _, caller := range []struct{ account, bearer string }{{apiAccount, otherDispatch}, {listenerAccount, ownDispatch}} {
			status, body := live.introspect(t, unbound, caller.bearer)
			if status != http.StatusOK || body["active"] != true || body["session"] != readerSession {
				t.Errorf("introspection of %s's token by %s = %d %v, want 200 and live under the session %s: the setting binds that row to no account", readerAccount, caller.account, status, body, readerSession)
			}
		}
	})

	t.Run("the batch route answers each position under the same binding", func(t *testing.T) {
		refusals := map[string]any{"account": "kubernetes:" + apiAccount, "bound": "kubernetes:" + listenerAccount, "session": heldSession}
		awaitLogCaughtUp(t, broker)
		before := len(recordsWith(broker.Log(), boundElsewhereMessage, refusals))
		for _, caller := range []struct {
			account, bearer string
			boundLive       bool
		}{{apiAccount, otherDispatch, false}, {listenerAccount, ownDispatch, true}} {
			status, body := live.postJSON(t, batchIntrospectPath, map[string]any{"tokens": []string{bound, unbound, bound}}, caller.bearer)
			results, _ := body["results"].([]any)
			if status != http.StatusOK || len(results) != 3 {
				t.Fatalf("batch introspection by %s = %d %v, want 200 and three results", caller.account, status, body)
			}
			answer := func(i int) map[string]any {
				item, _ := results[i].(map[string]any)
				got, _ := item["answer"].(map[string]any)
				return got
			}
			for _, at := range []int{0, 2} {
				if got := answer(at); caller.boundLive != (got["active"] == true && got["session"] == heldSession) ||
					!caller.boundLive && !reflect.DeepEqual(got, map[string]any{"active": false}) {
					t.Errorf("batch position %d, %s's token, read by %s = %v, want live %t: BROKER_EXCHANGE_INTROSPECTORS binds that row to %s alone", at, podAccount, caller.account, got, caller.boundLive, listenerAccount)
				}
			}
			if got := answer(1); got["active"] != true || got["session"] != readerSession {
				t.Errorf("batch position of %s's token read by %s = %v, want live under the session %s: the setting binds that row to no account", readerAccount, caller.account, got, readerSession)
			}
		}
		awaitLogCaughtUp(t, broker)
		lines := recordsWith(broker.Log(), boundElsewhereMessage, refusals)
		if len(lines) != before+1 || !carries(lines[len(lines)-1], map[string]any{"positions": 2}) {
			t.Errorf("the batch calls logged %v as refusal lines after the %d before them, want one line counting two positions: apiAccount's call refused two of its three positions", lines[min(before, len(lines)):], before)
		}
	})
}
