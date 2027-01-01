//go:build unix

package main

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestTheOperatorEndsASignInWhileDispatchIsAway(t *testing.T) {
	t.Parallel()
	const natsAudience = "envoy-nats"
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	github.PublishKey(t, "github-key")
	clusterKey, googleKey := cluster.PublishKey(t, "cluster-key"), google.PublishKey(t, "google-key")
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{person: projectaccess.MemberFull})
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
	broker.AwaitRecord(t, "person sign-in revocation relayed", map[string]any{"caller": "operator@" + pathOperator, "person": person, "signin": id})

	if status, body := plain.introspect(t, token, accountToken(t, cluster, clusterKey, listenerAccount)); status != http.StatusOK || body["active"] != false {
		t.Errorf("introspection of the ended sign-in's token = %d %v, want 200 with the token not live", status, body)
	}
	if status, body := trade(); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Errorf("the next trade of the ended sign-in = %d %v, want 400 invalid_grant", status, body)
	}
}
