package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/placeholder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dpopproof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const resultsBoundHost = "dispatch.ci-results.test"

const resultsProfiles = `{"profiles": [{"name": "DISPATCH_RESULTS_TOKEN", "proxy": {"hosts": ["` + resultsBoundHost + `"], "headers": ["Authorization"],
	"allow": [{"method": "POST", "pathPrefix": "/api/v1/projects/"}, {"method": "POST", "pathPrefix": "/api/v1/issues/"}], "kind": "dpop"}}]}`

const resultsUpstream = "BROKER_PROXY_PRIVATE_UPSTREAM=" + resultsBoundHost + "=https://" + resultsBoundHost

func resultsExchangeEnv(t *testing.T, databaseURL string, cluster, github *oidctest.Issuer, accessSeconds int) []string {
	t.Helper()
	env := append(exchangeEnv(t, databaseURL, cluster, github, accessSeconds), airlockEnv(t)...)
	return append(env,
		"BROKER_EXCHANGE_RESULT_WORKFLOWS="+exchangeRepository+"="+resultsWorkflow+"="+resultsWorkflowRef+"=refs/heads/*="+project+"="+person,
		"BROKER_PROFILES_FILE="+profilesFile(t, resultsProfiles), resultsUpstream)
}

func askedForThePlaceholder(form url.Values) url.Values {
	return with(form, "requested_token_type", oauthwire.TokenTypeProxyPlaceholder)
}

func postTokenAt(t *testing.T, addr, publicURL string, form url.Values) (int, map[string]any) {
	t.Helper()
	key := proofKey(t)
	compact, err := dpopproof.Sign(key, http.MethodPost, publicURL+"/v1/oauth/token", "", "")
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "http://"+addr+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", formContentType)
	request.Header.Set("DPoP", compact)
	response, err := brokerHTTP.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("decode the token answer: %v", err)
	}
	return response.StatusCode, body
}

func TestAPlaceholderExchangeNeedsNoRouteToTheBrokersOwnPublicURL(t *testing.T) {
	t.Parallel()
	const publicURL = "https://secrets.unreachable.test"
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	githubKey := github.PublishKey(t, "github-key")
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(resultsExchangeEnv(t, databaseURL, cluster, github, longAccessSeconds), "BROKER_PUBLIC_URL="+publicURL, giveUp)})
	broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on", "github": true, "result_workflows": 1})
	status, body := postTokenAt(t, broker.Addr, publicURL, askedForThePlaceholder(runForm(mintResultRunToken(t, github, githubKey, resultsBranch, "7"), "")))
	held, _ := body["access_token"].(string)
	if status != http.StatusOK || !strings.HasPrefix(held, placeholder.MintedPrefix(oauthwire.AirlockResultsWord)) || body["issued_token_type"] != oauthwire.TokenTypeProxyPlaceholder {
		t.Fatalf("the placeholder exchange with BROKER_PUBLIC_URL=%s = %d %v, want 200 with a result placeholder", publicURL, status, body)
	}
}

func TestTheBinaryTakesTheResultWorkflowAtTheDefaultBranchAlone(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	githubKey := github.PublishKey(t, "github-key")
	binary := buildBroker(t)
	env := resultsExchangeEnv(t, databaseURL, cluster, github, longAccessSeconds)
	served, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: served, Env: append(append([]string{}, env...), giveUp)})
	broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on", "github": true, "result_workflows": 1})
	publicURL := "http://" + broker.Addr

	status, body := postTokenAt(t, broker.Addr, publicURL, askedForThePlaceholder(runForm(mintRunToken(t, github, githubKey, resultsWorkflow, resultsBranch, "7"), "")))
	description, _ := body["error_description"].(string)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" || body["access_token"] != nil ||
		!strings.Contains(description, "the result entry of that workflow takes it at "+resultsWorkflowRef) {
		t.Errorf("the trade of a job written in the branch's own copy of %s = %d %v, want 400 invalid_request, no placeholder, and a refusal naming %s", resultsWorkflow, status, body, resultsWorkflowRef)
	}

	status, body = postTokenAt(t, broker.Addr, publicURL, askedForThePlaceholder(runForm(mintResultRunToken(t, github, githubKey, resultsBranch, "8"), "")))
	held, _ := body["access_token"].(string)
	if status != http.StatusOK || !strings.HasPrefix(held, placeholder.MintedPrefix(oauthwire.AirlockResultsWord)) {
		t.Errorf("the trade of a job written in %s at %s, called from the branch = %d %v, want 200 with a result placeholder", resultsWorkflow, resultsWorkflowRef, status, body)
	}

	oldForm := "BROKER_EXCHANGE_RESULT_WORKFLOWS=" + exchangeRepository + "=" + resultsWorkflow + "=refs/heads/*=" + project + "=" + person
	out := runRefusedBroker(t, binary, append(withoutSettings(env, "BROKER_EXCHANGE_RESULT_WORKFLOWS"), oldForm)...)
	for _, named := range []string{"BROKER_EXCHANGE_RESULT_WORKFLOWS", "<repository>=<workflow path>=<workflow ref>=<ref pattern>=<project>=<person>"} {
		if !strings.Contains(out, named) {
			t.Errorf("the broker given the old five-field entry refused to start, but its output does not name %s:\n%s", named, out)
		}
	}
}
