//go:build unix

package main

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestTheOperatorEndsASignInAndAMachineLoginWhileDispatchIsAway(t *testing.T) {
	t.Parallel()
	const natsAudience, other = "envoy-nats", "grace@" + signInDomain
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	github.PublishKey(t, "github-key")
	clusterKey, googleKey := cluster.PublishKey(t, "cluster-key"), google.PublishKey(t, "google-key")
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{person: projectaccess.MemberFull, other: projectaccess.MemberFull})
	keys := testnats.NewCalloutKeys(t)
	binary, giveUp := brokerGivingUp(t)
	env := append(googleExchangeEnv(t, storetest.URL(t), cluster, github, google, longAccessSeconds), calloutSeedEnv(t, keys)...)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(env, giveUp,
		"BROKER_PROJECT_ACCESS_URL="+dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-access-token", []byte(dispatch.Token+"\n")),
		"BROKER_NATS_URLS="+testnats.StartWithCallout(t, keys),
		"BROKER_NATS_K8S_AUDIENCE="+natsAudience,
		"BROKER_NATS_SERVICES=operator/-/*="+pathOperator,
	)})
	box, plain := newLiveBroker(broker.Addr, proofKey(t)), newPlainBroker(broker.Addr)
	trade := func() (int, map[string]any) {
		return box.exchange(t, signInForm(mintPersonToken(t, google, googleKey, person, deviceAudience, true, signInDomain),
			mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), "ada-box-1"))
	}
	status, body := trade()
	token, _ := body["access_token"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the sign-in of %s = %d %v, want an access token", person, status, body)
	}
	dispatchToken := accountToken(t, cluster, clusterKey, apiAccount)
	machineKey, otherKey := proofKey(t), proofKey(t)
	machine := newLiveBroker(broker.Addr, machineKey)
	access, refresh := machine.machineLogin(t, machineKey, dispatchToken)
	newLiveBroker(broker.Addr, otherKey).machineLoginAs(t, otherKey, dispatchToken, other, "example-host-laptop")
	podBroker{t: t, base: "http://" + broker.Addr, issuer: cluster, key: clusterKey, audience: enrolmentAudience}.logIn(registrarService, registrarAccount)
	loginsOf := func(of, bearer string) []string {
		t.Helper()
		status, body := plain.callAs(t, http.MethodGet, "/v1/launcher-credentials?approver="+url.QueryEscape(of), bearer, "", "")
		rows, _ := body["credentials"].([]any)
		if status != http.StatusOK {
			t.Fatalf("the machine logins of %s = %d %v, want 200", of, status, body)
		}
		ids := make([]string, len(rows))
		for i, row := range rows {
			ids[i], _ = row.(map[string]any)["credential_id"].(string)
		}
		return ids
	}
	notTheirs := loginsOf(other, dispatchToken)
	if len(notTheirs) != 2 {
		t.Fatalf("Dispatch's list of the machine logins of %s = %q, want their own and the service's", other, notTheirs)
	}
	dispatch.SetDown(true)

	claims := cluster.Claims(pathOperator, natsAudience)
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(10*time.Minute).Unix()
	operator := cluster.Mint(t, clusterKey, claims)
	status, body = plain.callAs(t, http.MethodGet, "/v1/person-signins?person="+url.QueryEscape(person), operator, "", "")
	rows, _ := body["signins"].([]any)
	if status != http.StatusOK || len(rows) != 1 {
		t.Fatalf("the operator's list of the sign-ins of %s = %d %v, want 200 with the one", person, status, body)
	}
	id, _ := rows[0].(map[string]any)["signin_id"].(string)
	if status, body := plain.postJSON(t, "/v1/person-signins/"+id+"/revoke", map[string]any{"person": person}, operator); status != http.StatusOK || body["state"] != "revoked" {
		t.Fatalf("the operator's revoke of the sign-in = %d %v, want 200 revoked", status, body)
	}
	broker.AwaitRecord(t, "person sign-in revoked", map[string]any{"caller": "operator@" + pathOperator, "person": person, "signin": id})

	if status, body := plain.introspect(t, token, accountToken(t, cluster, clusterKey, listenerAccount)); status != http.StatusOK || body["active"] != false {
		t.Errorf("introspection of the ended sign-in's token = %d %v, want 200 with the token not live", status, body)
	}
	if status, body := trade(); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Errorf("the next trade of the ended sign-in = %d %v, want 400 invalid_grant", status, body)
	}

	logins := loginsOf(person, operator)
	if len(logins) != 1 || slices.Contains(notTheirs, logins[0]) {
		t.Fatalf("the operator's list of the machine logins of %s = %q, want their own alone", person, logins)
	}
	end := func(login string) (int, map[string]any) {
		t.Helper()
		return plain.postJSON(t, "/v1/launcher-credentials/"+login+"/revoke-by-approver", map[string]any{"approver": person}, operator)
	}
	for _, login := range notTheirs {
		if status, body := end(login); status != http.StatusNotFound || body["code"] != "NOT_FOUND" {
			t.Errorf("the operator's revoke of a service's or another person's login as %s = %d %v, want 404 NOT_FOUND", person, status, body)
		}
	}
	if status, body := end(logins[0]); status != http.StatusOK || body["state"] != "revoked" {
		t.Fatalf("the operator's revoke of the machine login = %d %v, want 200 revoked", status, body)
	}
	machine.requireActive(t, access, dispatchToken, false, "the operator ended the login that it is of")
	if status, body := machine.post(t, machine.dpop, "/v1/oauth/token", url.Values{
		"grant_type": {refreshGrantType}, "refresh_token": {refresh}, "client_id": {oauthwire.ClientID},
	}, ""); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Errorf("the ended machine login's refresh = %d %v, want 400 invalid_grant", status, body)
	}
}
