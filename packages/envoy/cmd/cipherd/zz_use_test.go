//go:build unix

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestUseTheGuide(t *testing.T) {
	const natsAudience, who, other = "envoy-nats", "ada+ops@" + signInDomain, "grace@" + signInDomain
	const podService, podAccount = "person-ada", "system:serviceaccount:people:ada"
	page, err := os.ReadFile("../../../../docs/site/src/content/docs/broker/operate.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(page), "### End a person's access while Dispatch is away")
	section, _, _ = strings.Cut(section, "## Bind the actor pilot")
	var commands []string
	for line := range strings.Lines(section) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "printf ") {
			commands = append(commands, strings.ReplaceAll(line, person, who))
		}
	}
	if len(commands) != 4 {
		t.Fatalf("the guide's commands: %q", commands)
	}
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	github.PublishKey(t, "github-key")
	clusterKey, googleKey := cluster.PublishKey(t, "cluster-key"), google.PublishKey(t, "google-key")
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{who: projectaccess.MemberFull, other: projectaccess.MemberFull})
	keys := testnats.NewCalloutKeys(t)
	binary, giveUp := brokerGivingUp(t)
	env := append(googleExchangeEnv(t, storetest.URL(t), cluster, github, google, longAccessSeconds), calloutSeedEnv(t, keys)...)
	env = append(env, giveUp,
		"BROKER_PROJECT_ACCESS_URL="+dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-access-token", []byte(dispatch.Token+"\n")),
		"BROKER_NATS_URLS="+testnats.StartWithCallout(t, keys),
		"BROKER_NATS_K8S_AUDIENCE="+natsAudience,
		"BROKER_NATS_SERVICES=operator/-/*="+pathOperator,
		"BROKER_SERVICE_LOGINS="+registrarService+"="+registrarAccount+" "+podService+"="+podAccount,
		"BROKER_POD_OPERATORS="+who+"="+podAccount)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: env})
	plain := newPlainBroker(broker.Addr)
	form := func() url.Values {
		return signInForm(mintPersonToken(t, google, googleKey, who, deviceAudience, true, signInDomain),
			mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), "ada-box-1")
	}
	first, second := newLiveBroker(broker.Addr, proofKey(t)), newLiveBroker(broker.Addr, proofKey(t))
	status, body := first.exchange(t, form())
	t.Logf("USE sign-in, Dispatch up: %d token=%v", status, body["access_token"] != nil)
	dispatchToken := accountToken(t, cluster, clusterKey, apiAccount)
	machineKey, otherKey := proofKey(t), proofKey(t)
	machine := newLiveBroker(broker.Addr, machineKey)
	_, refresh := machine.machineLoginAs(t, machineKey, dispatchToken, who, revocationHost)
	newLiveBroker(broker.Addr, otherKey).machineLoginAs(t, otherKey, dispatchToken, other, "example-host-laptop")
	service := podBroker{t: t, base: "http://" + broker.Addr, issuer: cluster, key: clusterKey, audience: enrolmentAudience}.logIn(registrarService, registrarAccount)
	status, body = plain.callAs(t, http.MethodGet, "/v1/launcher-credentials?approver="+url.QueryEscape(who), dispatchToken, "", "")
	all, _ := body["credentials"].([]any)
	t.Logf("USE Dispatch's list of the machine logins: %d, %d rows", status, len(all))
	dispatch.SetDown(true)

	claims := cluster.Claims(pathOperator, natsAudience)
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(10*time.Minute).Unix()
	operator := cluster.Mint(t, clusterKey, claims)
	run := func(command, old, id string) map[string]any {
		t.Helper()
		command = strings.Replace(command, old, id, 1)
		sh := exec.Command("sh", "-c", command)
		sh.Env = append(os.Environ(), "TOKEN="+operator, "AGENT_SECRETS_URL=http://"+broker.Addr)
		began := time.Now()
		out, err := sh.Output()
		t.Logf("USE $ %s\n%s (%v, %s)", command, out, err, time.Since(began).Round(time.Millisecond))
		var answer map[string]any
		_ = json.Unmarshal(out, &answer)
		return answer
	}
	idOf := func(answer map[string]any, list, field string) string {
		rows, _ := answer[list].([]any)
		if len(rows) != 1 {
			t.Fatalf("%d rows under %s", len(rows), list)
		}
		id, _ := rows[0].(map[string]any)[field].(string)
		return id
	}
	run(`printf 'Authorization: Bearer %s' "$TOKEN" | curl -s -H @- "$AGENT_SECRETS_URL/v1/person-signins?person=`+who+`"`, "", "")
	signIn := idOf(run(commands[0], "", ""), "signins", "signin_id")
	run(commands[1], "<signin_id>", signIn)
	login := idOf(run(commands[2], "", ""), "credentials", "credential_id")
	run(commands[3], "<credential_id>", service.credentialID)
	run(commands[3], "<credential_id>", "ada")
	run(strings.Replace(commands[2], `--data-urlencode "approver=`+who+`" `, "", 1), "", "")
	run(strings.Replace(commands[3], who, other, 1), "<credential_id>", login)
	run(commands[3], "<credential_id>", login)
	run(commands[3], "<credential_id>", login)
	run(commands[2], "", "")

	pods := podBroker{t: t, base: "http://" + broker.Addr, issuer: cluster, key: clusterKey, audience: enrolmentAudience}
	copied := mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, "ada-pod-1")
	podLogin := func(what string) {
		t.Helper()
		request, err := record.Sign(proofKey(t), pods.base, []record.AuthorizationDetail{
			{Type: record.KindLauncherCredential, Identifier: "example-host-pod", Service: podService},
		}, "", "", nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		status, answer := pods.post("/v1/launcher-credentials/token", nil, map[string]any{"token": copied, "request": request})
		t.Logf("USE %s: %d %s", what, status, answer)
	}
	podLogin("the pod logs in with its token")
	run(commands[3], "<credential_id>", idOf(run(commands[2], "", ""), "credentials", "credential_id"))
	podLogin("the same token again, after its login was ended")
	fresh := operator
	claims["iat"], claims["exp"] = time.Now().Add(-70*time.Minute).Unix(), time.Now().Add(-60*time.Minute).Unix()
	operator = cluster.Mint(t, clusterKey, claims)
	t.Log("USE with the operator's first token, an hour later")
	run(commands[2], "", "")
	operator = fresh
	t.Log("USE with a new token")
	run(commands[3], "<credential_id>", idOf(run(commands[2], "", ""), "credentials", "credential_id"))
	run(commands[2], "", "")

	status, body = first.exchange(t, form())
	t.Logf("USE the ended key trades: %d %v %v", status, body["error"], body["error_description"])
	status, body = machine.post(t, machine.dpop, "/v1/oauth/token", url.Values{"grant_type": {refreshGrantType}, "refresh_token": {refresh}, "client_id": {oauthwire.ClientID}}, "")
	t.Logf("USE the ended machine login refreshes: %d %v %v", status, body["error"], body["error_description"])
	status, body = second.exchange(t, form())
	t.Logf("USE not blocked with Google, a new key signs in, Dispatch down: %d token=%v %v", status, body["access_token"] != nil, body["error_description"])
	status, body = plain.callAs(t, http.MethodGet, "/v1/grants?approver="+url.QueryEscape(who), operator, "", "")
	t.Logf("USE wrong: another of Dispatch's routes: %d %v", status, body)
	for _, message := range []string{"person sign-in revoked", "machine login revocation requested"} {
		for _, line := range recordsWith(broker.Log(), message, nil) {
			t.Logf("USE log: %v", line)
		}
	}
	command := func(extra []string, arguments ...string) {
		cmd := exec.Command(binary, arguments...)
		cmd.Env = append(append(append(os.Environ(), productionEnv(t, env)...), env...), extra...)
		out, err := cmd.CombinedOutput()
		text := string(out)
		t.Logf("USE broker %q %q: %v\n%s", extra, arguments, err, text[:min(len(text), 900)])
	}
	command(nil, endSessionsCommand, who)
}
