package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func TestTheProjectSettingBuildsNoHoldGate(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(projectAccessEnv(t, databaseURL, cluster, github, projectAccessStandIn(t)), giveUp)})
	broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on"})
	requireHealthy(t, broker.Addr)

	boot := broker.Log()
	project := recordsWith(boot, "project access check", nil)
	hold := recordsWith(boot, "hold of refused people", nil)
	if len(project) != 1 || project[0]["state"] != "on" || len(hold) != 1 || hold[0]["state"] != "off" {
		t.Fatalf("with BROKER_PROJECT_ACCESS_URL set and no hold source, cipherd logged project access %v and hold of refused people %v, want project access on and hold off", project, hold)
	}
}

func TestARefusedPersonReadMakesNobodyUncheckable(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	dispatch := projectAccessStandIn(t)
	upstream, err := url.Parse(dispatch.URL)
	if err != nil {
		t.Fatal(err)
	}
	projects := httputil.NewSingleHostReverseProxy(upstream)
	var refusePerson atomic.Bool
	access := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/access/person" && refusePerson.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"code":"ACCESS_ACCOUNT_REQUIRED","error":"the broker's person read was refused"}`)
			return
		}
		projects.ServeHTTP(w, r)
	}))
	t.Cleanup(access.Close)

	binary, giveUp := brokerGivingUp(t)
	env := append(projectAccessEnv(t, databaseURL, cluster, github, dispatch), giveUp,
		"BROKER_PROJECT_ACCESS_URL="+access.URL,
		"BROKER_EXCHANGE_ACCOUNTS="+podAccount+"="+privateProject+"="+privateOwner)
	start := func() *brokerProcess {
		broker := startBroker(t, brokerOptions{Binary: binary, Env: env})
		broker.AwaitRecord(t, "project access check", map[string]any{"state": "on"})
		return broker
	}
	broker := start()
	key := proofKey(t)
	live := newLiveBroker(broker.Addr, key)
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession,
		accountToken(t, cluster, clusterKey, registrarAccount))
	form := exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession)
	status, body := live.exchange(t, form)
	token, _ := body["access_token"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the pod's trade for %s before Dispatch refuses the person read answered %d %v %v, want 200 and a token", privateOwner, status, body["error"], body["error_description"])
	}
	status, body = live.introspect(t, token, apiToken)
	if status != http.StatusOK || body["active"] != true || body["person"] != privateOwner || body["held"] == true {
		t.Fatalf("introspection before Dispatch refuses the person read answered %d %v, want an active unheld token for %s", status, body, privateOwner)
	}

	broker.Terminate(t)
	if err := broker.AwaitExit(t); err != nil {
		t.Fatalf("stop the first broker: %v\n%s", err, broker.Log())
	}
	refusePerson.Store(true)
	live = newLiveBroker(start().Addr, key)

	status, body = live.introspect(t, token, apiToken)
	if status != http.StatusOK || body["active"] != true || body["person"] != privateOwner || body["held"] == true {
		t.Errorf("introspection while Dispatch refuses the person read answered %d %v, want an active unheld token for %s", status, body, privateOwner)
	}
	status, body = live.exchange(t, form)
	if minted, _ := body["access_token"].(string); status != http.StatusOK || minted == "" {
		t.Errorf("the pod's trade for %s while Dispatch refuses the person read answered %d %v %v, want 200 and a token", privateOwner, status, body["error"], body["error_description"])
	}
}
