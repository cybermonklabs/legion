package main

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const boundElsewhereMessage = "broker: introspection answered a token bound to other accounts as not live"

func TestTheBinaryAnswersABoundTokenLiveToItsIntrospectorsAlone(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	t.Log("forcing: the cluster's issuer holds each key-set answer 12 s")
	cluster.DelayKeys(12 * time.Second)
	otherDispatch := accountToken(t, cluster, clusterKey, apiAccount)
	ownDispatch := accountToken(t, cluster, clusterKey, listenerAccount)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)

	env := append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
		"BROKER_EXCHANGE_INTROSPECTORS="+podAccount+"="+listenerAccount)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(env, giveUp)})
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
