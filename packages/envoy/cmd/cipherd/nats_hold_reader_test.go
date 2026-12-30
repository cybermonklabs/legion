//go:build unix

package main

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsholdwire"
)

func TestTheBrokerStartsWithOnlyAGoogleHoldReader(t *testing.T) {
	google := oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	baseEnv := []string{
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_GOOGLE_OIDC_ISSUER=" + google.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE=" + machineAudience,
		"BROKER_NATS_HOLD_READERS=google:" + googleListenerAccount,
		"BROKER_VM_SERVICES=",
		"BROKER_API_ACCOUNTS=",
	}
	broker := startBroker(t, brokerOptions{Env: baseEnv})
	live := newPlainBroker(broker.Addr)
	token := googleCallerToken(t, google, googleKey, machineAudience)
	status, body := live.callAs(t, http.MethodGet, "/v1/nats-hold", token, "", "")
	if status != http.StatusNotFound || body["error"] != "no_row" || body["hold_read"] != false {
		t.Fatalf("sole Google reader = %d %v, want authenticated no_row with hold_read false", status, body)
	}
	for _, version := range []struct {
		values []string
		status int
	}{
		{[]string{"1"}, http.StatusNotFound},
		{[]string{""}, http.StatusBadRequest},
		{[]string{"2"}, http.StatusBadRequest},
		{[]string{"1", "1"}, http.StatusBadRequest},
		{[]string{"1, 1"}, http.StatusBadRequest},
	} {
		status, header, raw := live.sendWithHeader(t, live.plain, brokerCall{
			method: http.MethodGet, path: "/v1/nats-hold", bearer: token,
			header: http.Header{natsholdwire.SnapshotHeader: version.values},
		})
		if status != version.status {
			t.Fatalf("snapshot %v = %d %s", version.values, status, raw)
		}
		ack := header.Values(natsholdwire.SnapshotHeader)
		if status == http.StatusNotFound {
			decoded, err := natsholdwire.DecodeNoRow(raw)
			if err != nil || decoded.AnswerID == "" || decoded.HoldRead == nil || *decoded.HoldRead ||
				len(ack) != 1 || ack[0] != "1" {
				t.Fatalf("production no_row acknowledgment/body = %v %s (%v)", ack, raw, err)
			}
		} else {
			var refusal struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(raw, &refusal); err != nil || refusal.Error != "bad_request" || len(ack) != 0 {
				t.Fatalf("invalid marked version = %d %v %s", status, ack, raw)
			}
		}
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/v1/nats-hold/records?hold_id=hold-r&kind=done"},
		{http.MethodGet, "/v1/nats-hold/cutover"},
		{http.MethodGet, "/v1/pending?approver=ada@example.com"},
	} {
		status, body := live.callAs(t, route.method, route.path, token, "application/json", `{}`)
		if status != http.StatusForbidden {
			t.Errorf("sole reader %s %s = %d %v, want 403", route.method, route.path, status, body)
		}
	}

	request, err := http.NewRequest(http.MethodHead, "http://"+broker.Addr+"/v1/nats-hold", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("sole reader HEAD = %d, want 403", response.StatusCode)
	}
	const (
		natsAudience    = "envoy-nats"
		operatorAccount = "system:serviceaccount:envoy-operator:envoy-operator"
	)
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	operatorKey, signingKey := holdKeyText(t)
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	withCallout := append(append([]string{}, baseEnv...), calloutSeedEnv(t, keys)...)
	withCallout = append(withCallout,
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_NATS_URLS="+hub,
		"BROKER_NATS_GOOGLE_AUDIENCE=envoy-nats-google",
		"BROKER_K8S_OIDC_ISSUER="+cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=example-broker-pod",
		"BROKER_NATS_K8S_AUDIENCE="+natsAudience,
		"BROKER_NATS_SERVICES=operator/-/*="+operatorAccount,
		"BROKER_NATS_HOLD_SIGNING_KEYS="+signingKey,
	)
	callout := startBroker(t, brokerOptions{Env: withCallout})
	callout.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
	operatorToken := func() string {
		claims := cluster.Claims(operatorAccount, natsAudience)
		now := time.Now()
		claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
		return cluster.Mint(t, clusterKey, claims)
	}
	holdWritesRefuseTheReader(t, newPlainBroker(callout.Addr), token, operatorToken, operatorKey)
	refusals, connects := map[string]float64{}, 0
	for _, row := range []struct{ audience, reason string }{
		{machineAudience, "service_token_not_verified"},
		{"envoy-nats-google", "service_not_listed"},
	} {
		conn, err := nats.Connect(hub, nats.UserInfo(natscred.ServiceUser, googleCallerToken(t, google, googleKey, row.audience)), nats.NoReconnect())
		if err == nil {
			conn.Close()
			t.Fatalf("hold reader connected to NATS using audience %s without a NATS service entry", row.audience)
		}
		connects++
		refusals[`kind="service",outcome="refused",reason="`+row.reason+`"`]++
		counted := testwait.Until(t, "broker_nats_callout_decisions_total to count the reader's connect with audience "+row.audience, func() (map[string]float64, bool) {
			refused, total := map[string]float64{}, 0.0
			for labels, n := range scrapeMetric(t, callout.MetricsAddr(t), "broker_nats_callout_decisions_total") {
				if strings.Contains(labels, `outcome="refused"`) && n > 0 {
					refused[labels], total = n, total+n
				}
			}
			return refused, total >= float64(connects)
		})
		if !maps.Equal(counted, refusals) {
			t.Fatalf("broker_nats_callout_decisions_total refusals after the reader's connect with audience %s = %v, want %v", row.audience, counted, refusals)
		}
	}
}

func TestTheBrokerStartsWithAClusterHoldReader(t *testing.T) {
	const (
		natsAudience = "envoy-nats"
		reader       = "system:serviceaccount:example-ns:example-topology"
	)
	cluster, other := oidctest.New(t), oidctest.New(t)
	clusterKey, otherKey := cluster.PublishKey(t, "cluster-key"), other.PublishKey(t, "other-key")
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	_, signingKey := holdKeyText(t)
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{Env: append([]string{
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_NATS_URLS=" + hub,
		"BROKER_K8S_OIDC_ISSUER=example-cluster=" + cluster.URL() + ",other-cluster=" + other.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=example-broker-pod",
		"BROKER_NATS_K8S_AUDIENCE=" + natsAudience,
		"BROKER_NATS_SERVICES=operator/-/*=system:serviceaccount:envoy-operator:envoy-operator",
		"BROKER_NATS_HOLD_SIGNING_KEYS=" + signingKey,
		"BROKER_NATS_HOLD_CLUSTER_READERS=" + reader + "=example-cluster",
	}, calloutSeedEnv(t, keys)...)})
	broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
	live := newPlainBroker(broker.Addr)
	token := audienceToken(t, cluster, clusterKey, reader, natsAudience, "", false)
	if status, body := live.callAs(t, http.MethodGet, "/v1/nats-hold", token, "", ""); status != http.StatusNotFound || body["error"] != "no_row" {
		t.Fatalf("the reader's read of the hold = %d %v, want 404 no_row", status, body)
	}
	if status, body := live.callAs(t, http.MethodGet, "/v1/nats-hold", audienceToken(t, other, otherKey, reader, natsAudience, "", false), "", ""); status != http.StatusForbidden {
		t.Fatalf("the read of the same account in another cluster = %d %v, want 403", status, body)
	}
	if conn, err := nats.Connect(hub, nats.UserInfo(natscred.ServiceUser, token), nats.NoReconnect()); !errors.Is(err, nats.ErrAuthorization) {
		if err == nil {
			conn.Close()
		}
		t.Fatalf("a hold reader that no NATS service lists connected to the hub with %v, want an authorization refusal", err)
	}
}

func holdWritesRefuseTheReader(t *testing.T, broker *liveBroker, reader string, operator func() string, key ed25519.PrivateKey) {
	sign := func(lines []string) string {
		t.Helper()
		sig, err := signedrecord.Sign(key, lines)
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
	encoded := func(body map[string]any) string {
		t.Helper()
		if body == nil {
			return ""
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	signedRow := func(gen uint64, phase, holdID string) (string, string) {
		at := time.Now().UTC().Truncate(time.Microsecond)
		return at.Format(time.RFC3339Nano), sign(signedrecord.HoldRow(gen, phase, holdID, at))
	}
	move := func(expected uint64, phase, holdID string) map[string]any {
		at, sig := signedRow(expected+1, phase, holdID)
		return map[string]any{"expected_gen": expected, "phase": phase, "hold_id": holdID, "reason": "the test moves the row", "signed_at": at, "sig": sig}
	}
	as := func(bearer, who, method, path, body string) (int, []byte) {
		t.Helper()
		return broker.send(t, broker.plain, brokerCall{method: method, path: path, contentType: "application/json", body: body, bearer: bearer,
			header: http.Header{natsholdwire.SnapshotHeader: {"1"}}, shown: body + " (as " + who + ")"})
	}
	refusedThenAccepted := func(method, path string, body map[string]any, accepted int) {
		t.Helper()
		raw := encoded(body)
		status, answer := as(reader, "the hold reader", method, path, raw)
		var refusal struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(answer, &refusal); err != nil || status != http.StatusForbidden || refusal.Error != "not_operator" {
			t.Errorf("the hold reader's %s %s with the operator's body = %d %s, want 403 not_operator", method, path, status, answer)
		}
		if status, answer := as(operator(), "the operator", method, path, raw); status != accepted {
			t.Fatalf("the operator's %s %s with the hold reader's body = %d %s, want %d", method, path, status, answer, accepted)
		}
	}
	at, sig := signedRow(1, "released", "")
	refusedThenAccepted(http.MethodPost, "/v1/nats-hold/restore", map[string]any{
		"gen": 1, "phase": "released", "hold_id": "", "reason": "the test restores the row", "signed_at": at, "sig": sig,
	}, http.StatusOK)
	refusedThenAccepted(http.MethodPut, "/v1/nats-hold", move(1, "prepare", "hold-w"), http.StatusOK)
	const cohort = `{"threshold":3}`
	refusedThenAccepted(http.MethodPut, "/v1/nats-hold/records", map[string]any{
		"hold_id": "hold-w", "kind": "cohort", "key": "cohort", "value": json.RawMessage(cohort), "expected_gen": 0, "expected_hold_gen": 2,
		"sig": sign(signedrecord.Record("hold-w", "cohort", "cohort", 1, []byte(cohort))),
	}, http.StatusOK)
	deletion := url.Values{"hold_id": {"hold-w"}, "kind": {"cohort"}, "key": {"cohort"}, "gen": {"1"},
		"sig": {sign(signedrecord.RecordDelete("hold-w", "cohort", "cohort", 1))}}
	refusedThenAccepted(http.MethodDelete, "/v1/nats-hold/records?"+deletion.Encode(), nil, http.StatusNoContent)
	if status, answer := as(operator(), "the operator", http.MethodPut, "/v1/nats-hold", encoded(move(2, "held", "hold-w"))); status != http.StatusOK {
		t.Fatalf("the operator's move to held = %d %s, want 200", status, answer)
	}
	refusedThenAccepted(http.MethodPut, "/v1/nats-hold/cutover", map[string]any{
		"family": "session", "state": "done", "hold_id": "hold-w", "sig": sign(signedrecord.Cutover("session", "done", "hold-w", 3)),
	}, http.StatusOK)
}
