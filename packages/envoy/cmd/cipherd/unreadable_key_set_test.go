package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

// If this test fails because it is brittle, delete it.
func TestTheBinaryAnswersAnUnreadableKeySet503WithItsRetryAfter(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	githubKey := github.PublishKey(t, "github-key")
	cluster.FailKeys(http.StatusServiceUnavailable)

	key := proofKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds), giveUp)})
	broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on"})
	live := newLiveBroker(broker.Addr, key)

	status, body := live.exchange(t, runForm(mintRunToken(t, github, githubKey, releaseWorkflow, "refs/heads/main", "7"), "ci-release"))
	runToken, _ := body["access_token"].(string)
	if status != http.StatusOK || runToken == "" {
		t.Fatalf("the exchange of a run of %s while the cluster's key set cannot be read = %d %v, want 200 with an access token: that trade reads GitHub's key set, not the cluster's", releaseWorkflow, status, body)
	}
	if fetches := cluster.JWKSFetches(); fetches != 0 {
		t.Fatalf("the cluster issuer served %d key-set reads before the first check of one of its tokens, want none: the boot reads its discovery document alone, so the first check below is the first read of the set", fetches)
	}

	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)
	podToken := mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID)
	const authority = `{"scope":"named","read_only":false,"approve_only":false,"projects":["` + project + `"],"binding_generation":0,"on_behalf_of":"person:` + person + `"}`
	answers := unreadablekeysettest.Read(t)
	var sent time.Time
	rows := []struct {
		name   string
		client *http.Client
		call   func(t *testing.T) brokerCall
		outage unreadablekeysettest.Answer
		served func(t *testing.T, status int, body []byte)
	}{
		{
			name:   "a listed caller's introspection of a live token",
			client: live.plain,
			call: func(*testing.T) brokerCall {
				return formCall("/v1/oauth/introspect", url.Values{"token": {runToken}}, apiToken)
			},
			outage: answers.JSONRoute,
			served: func(t *testing.T, status int, body []byte) {
				var answer oauthwire.Introspection
				if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK {
					t.Fatalf("the introspection = %d %s (%v), want 200 with the token's introspection", status, body, err)
				}
				ciphertest.RequireValidFor(t, answer, sent, time.Now())
				want := oauthwire.Introspection{
					Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt, Session: "ci-release", Person: person,
					ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: json.RawMessage(authority),
				}
				if !reflect.DeepEqual(answer, want) || answer.ExpiresAt <= time.Now().Unix() {
					t.Fatalf("the introspection answered %+v, want %+v with an expiry in the future: the run's token, live, read back whole", answer, want)
				}
			},
		},
		{
			name:   "a pod's token exchange",
			client: live.dpop,
			call: func(*testing.T) brokerCall {
				return formCall("/v1/oauth/token", exchangeForm(podToken, heldSession), "")
			},
			outage: answers.TokenEndpoint,
			served: func(t *testing.T, status int, body []byte) {
				var answer map[string]any
				if err := json.Unmarshal(body, &answer); err != nil {
					t.Fatalf("the exchange answered %d %s, which is not JSON: %v", status, body, err)
				}
				if accessToken, _ := answer["access_token"].(string); status != http.StatusOK || accessToken == "" ||
					answer["token_type"] != "DPoP" || answer["issued_token_type"] != oauthwire.SubjectTokenTypeAccessToken {
					t.Fatalf("the exchange of %s's pod token = %d %v, want 200 with a DPoP-bound access token of type %s", podAccount, status, answer, oauthwire.SubjectTokenTypeAccessToken)
				}
				if !bytes.Contains(body, []byte(`"`+oauthwire.ExtraAuthority+`":`+authority)) {
					t.Errorf("the exchange answered the authority %v, want the text %s", answer[oauthwire.ExtraAuthority], authority)
				}
			},
		},
		{
			name:   "the daemon's token login",
			client: live.plain,
			call: func(t *testing.T) brokerCall {
				request, err := record.Sign(proofKey(t), live.base, []record.AuthorizationDetail{
					{Type: record.KindLauncherCredential, Identifier: "example-host-" + registrarService, Service: registrarService},
				}, "", "", nil, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				return jsonCall(t, "/v1/launcher-credentials/token", map[string]any{"token": registrarToken, "request": request}, "")
			},
			outage: answers.JSONRoute,
			served: func(t *testing.T, status int, body []byte) {
				var login struct {
					CredentialID string `json:"credential_id"`
				}
				if err := json.Unmarshal(body, &login); err != nil || status != http.StatusOK || login.CredentialID == "" {
					t.Fatalf("%s's token login as %s = %d %s (%v), want 200 with a credential_id", registrarAccount, registrarService, status, body, err)
				}
			},
		},
	}

	var answered time.Time
	var wait time.Duration
	for _, row := range rows {
		t.Run("while the cluster's key set cannot be read, "+row.name+" is answered 503 with Retry-After 5", func(t *testing.T) {
			status, header, body := live.sendWithHeader(t, row.client, row.call(t))
			answered = time.Now()
			got := unreadablekeysettest.Captured(t, row.outage.Request, status, header, body)
			if !reflect.DeepEqual(got, row.outage) {
				t.Fatalf("the answer = %d, Retry-After %q, Content-Type %q, %s; want %d, Retry-After %q, Content-Type %q, %s: the answer the clients replay, since the check reached no verdict on the token",
					got.Status, got.RetryAfter, got.ContentType, got.Body, row.outage.Status, row.outage.RetryAfter, row.outage.ContentType, row.outage.Body)
			}
			seconds, err := strconv.Atoi(got.RetryAfter)
			if err != nil {
				t.Fatalf("Retry-After %q is no number of seconds: %v", got.RetryAfter, err)
			}
			wait = max(wait, time.Duration(seconds)*time.Second)
		})
	}
	if t.Failed() {
		return
	}

	cluster.FailKeys(0)
	time.Sleep(time.Until(answered.Add(wait)))
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession, registrarToken)
	for _, row := range rows {
		t.Run("once the set answers again and Retry-After has passed, "+row.name+" is answered as today", func(t *testing.T) {
			sent = time.Now()
			status, body := live.send(t, row.client, row.call(t))
			row.served(t, status, body)
		})
	}
}
