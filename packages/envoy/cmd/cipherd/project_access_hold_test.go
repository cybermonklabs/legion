package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestTheCompiledBrokerUsesKeptProjectAndMemberKindDuringDispatchOutage(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	dispatch := projectAccessStandIn(t)
	binary, giveUp := brokerGivingUp(t)
	env := append(projectAccessEnv(t, databaseURL, cluster, github, dispatch), giveUp)
	start := func() *brokerProcess {
		broker := startBroker(t, brokerOptions{Binary: binary, Env: env})
		broker.AwaitRecord(t, "project access check", map[string]any{"state": "on"})
		return broker
	}
	broker := start()
	key := proofKey(t)
	live := newLiveBroker(broker.Addr, key)
	machine, _ := live.machineLoginAs(t, key, apiToken, privateOwner, "project-access-outage")
	trade := func(project string) (int, map[string]any) {
		form := machineTrade(machine, "project-access-outage", project)
		form.Set(oauthwire.FormMember, "true")
		return live.exchange(t, form)
	}
	requireTrade := func(project string) {
		t.Helper()
		status, body := trade(project)
		token, _ := body["access_token"].(string)
		if status != http.StatusOK || token == "" {
			t.Fatalf("trade for %s = %d %v %v, want 200 and a token", project, status, body["error"], body["error_description"])
		}
		status, answer := live.introspect(t, token, apiToken)
		if status != http.StatusOK || answer["person"] != privateOwner || answer["active"] != true || !slices.Equal(projectsOf(t, answer), []string{project}) {
			t.Fatalf("introspection for %s = %d %v, want an active token naming only that project for %s", project, status, answer, privateOwner)
		}
	}
	requireTrade(publicProject)
	requireTrade(privateProject)

	conn := connectTo(t, databaseURL)
	testwait.Until(t, "the broker to keep the member kind and both project answers", func() (int, bool) {
		var rows int
		err := conn.QueryRow(t.Context(), `select
			(select count(*) from person_member_kind where person = $1 and member_kind = 'full') +
			(select count(*) from project_standing where person = $1 and project in ($2, $3) and visible)`,
			privateOwner, publicProject, privateProject).Scan(&rows)
		if err != nil {
			t.Fatal(err)
		}
		return rows, rows == 3
	})
	stopBroker(t, broker)

	kind, err := conn.Exec(t.Context(), `update person_member_kind set as_of = now() - interval '2 hours' where person = $1 and member_kind = 'full'`, privateOwner)
	if err != nil || kind.RowsAffected() != 1 {
		t.Fatalf("age the broker's kept full member kind: %v %v, want exactly one row", kind, err)
	}
	projects, err := conn.Exec(t.Context(), `update project_standing set asked_at = now() - interval '2 hours' where person = $1 and project in ($2, $3) and visible`, privateOwner, publicProject, privateProject)
	if err != nil || projects.RowsAffected() != 2 {
		t.Fatalf("age the broker's kept project answers: %v %v, want both visible rows", projects, err)
	}

	dispatch.SetDown(true)
	broker = start()
	live = newLiveBroker(broker.Addr, key)
	requireTrade(publicProject)
	if status, body := trade(privateProject); status != http.StatusServiceUnavailable || body["error"] != "temporarily_unavailable" || body["access_token"] != nil {
		t.Fatalf("private-project trade during the outage = %d %v %v, want 503 temporarily_unavailable and no token", status, body["error"], body["error_description"])
	}
	stopBroker(t, broker)

	dispatch.SetRow(publicProject, projectaccesstest.Row{Visibility: "private", Owner: restricted})
	dispatch.SetDown(false)
	live = newLiveBroker(start().Addr, key)
	if status, body := trade(publicProject); status != http.StatusBadRequest || body["error"] != "invalid_request" || body["access_token"] != nil {
		t.Fatalf("trade after Dispatch hides the project = %d %v %v, want 400 invalid_request and no token", status, body["error"], body["error_description"])
	}
}
