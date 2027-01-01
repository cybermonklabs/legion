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

func TestUseTheOperatorsRoutes(t *testing.T) {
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
	plain := newPlainBroker(broker.Addr)
	form := func() url.Values {
		return signInForm(mintPersonToken(t, google, googleKey, person, deviceAudience, true, signInDomain),
			mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), "ada-box-1")
	}
	first, second := newLiveBroker(broker.Addr, proofKey(t)), newLiveBroker(broker.Addr, proofKey(t))
	status, body := first.exchange(t, form())
	t.Logf("USE first sign-in, Dispatch up: %d token=%v", status, body["access_token"] != nil)
	dispatch.SetDown(true)
	claims := cluster.Claims(pathOperator, natsAudience)
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(10*time.Minute).Unix()
	operator := cluster.Mint(t, clusterKey, claims)
	call := func(what, method, path, token, sent string) map[string]any {
		kind := ""
		if sent != "" {
			kind = "application/json"
		}
		status, body := plain.callAs(t, method, path, token, kind, sent)
		t.Logf("USE %s: %d %v", what, status, body)
		return body
	}
	list := "/v1/person-signins?person=" + url.QueryEscape(person)
	rows, _ := call("the operator lists, Dispatch down", http.MethodGet, list, operator, "")["signins"].([]any)
	id, _ := rows[0].(map[string]any)["signin_id"].(string)
	revoke := "/v1/person-signins/" + id + "/revoke"
	call("wrong: a list with no person", http.MethodGet, "/v1/person-signins", operator, "")
	call("wrong: another person's name", http.MethodPost, revoke, operator, `{"person":"grace@example.com"}`)
	call("wrong: a name, not an id", http.MethodPost, "/v1/person-signins/ada/revoke", operator, `{"person":"`+person+`"}`)
	call("wrong: an API-audience token of the operator", http.MethodGet, list, accountToken(t, cluster, clusterKey, pathOperator), "")
	call("wrong: another of Dispatch's routes", http.MethodGet, "/v1/grants?approver="+url.QueryEscape(person), operator, "")
	call("the operator revokes", http.MethodPost, revoke, operator, `{"person":"`+person+`"}`)
	call("the operator revokes again", http.MethodPost, revoke, operator, `{"person":"`+person+`"}`)
	status, body = first.exchange(t, form())
	t.Logf("USE the ended key trades: %d %v %v", status, body["error"], body["error_description"])
	status, body = second.exchange(t, form())
	t.Logf("USE the person signs in again with a new key, Dispatch still down: %d token=%v %v", status, body["access_token"] != nil, body["error_description"])
	for _, line := range recordsWith(broker.Log(), "person sign-in revocation relayed", nil) {
		t.Logf("USE log: %v", line)
	}
}
