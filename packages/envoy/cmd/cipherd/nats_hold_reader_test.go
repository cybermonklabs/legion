//go:build unix

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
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
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/v1/nats-hold/records?hold_id=hold-r&kind=done"},
		{http.MethodGet, "/v1/nats-hold/cutover"},
		{http.MethodPut, "/v1/nats-hold"},
		{http.MethodPost, "/v1/nats-hold/restore"},
		{http.MethodDelete, "/v1/nats-hold/records"},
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
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	withCallout := append(append([]string{}, baseEnv...), calloutSeedEnv(t, keys)...)
	withCallout = append(withCallout,
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_NATS_URLS="+hub,
		"BROKER_NATS_GOOGLE_AUDIENCE=envoy-nats-google",
	)
	callout := startBroker(t, brokerOptions{Env: withCallout})
	callout.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
	for _, audience := range []string{machineAudience, "envoy-nats-google"} {
		conn, err := nats.Connect(hub, nats.UserInfo(natscred.ServiceUser, googleCallerToken(t, google, googleKey, audience)), nats.NoReconnect())
		if err == nil {
			conn.Close()
			t.Fatalf("hold reader connected to NATS using audience %s without a NATS service entry", audience)
		}
	}
}
