package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// This checks startup's first authenticated outbound call. The broker stand-in
// refuses that call so startup stops before NATS. The mounted transport test
// proves accepted workload tokens and the subsequent real relay delivery.
func TestEdgeStartupUsesOnlyTheDeliveryBrokerForPublisherAdmission(t *testing.T) {
	const (
		brokerToken  = "fixture-broker-http-audience"
		natsToken    = "fixture-nats-audience"
		privacyToken = "fixture-dispatch-privacy-audience"
	)
	dir := t.TempDir()
	writeToken := func(name, token string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(token+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	brokerFile := writeToken("broker", brokerToken)
	natsFile := writeToken("nats", natsToken)
	privacyFile := writeToken("privacy", privacyToken)

	type request struct {
		method, path, authorization, nats, operation string
	}
	calls := make(chan request, 8)
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Operation string `json:"operation"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		calls <- request{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), r.Header.Get("X-Envoy-Publisher-NATS-Token"), body.Operation}
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(broker.Close)
	privacyCalls := make(chan struct{}, 8)
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		privacyCalls <- struct{}{}
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(dispatch.Close)

	binary := cmdtest.Build(t, "envoy-listener")
	env := []string{
		"ENVOY_DELIVERY_BROKER_URL=" + broker.URL,
		"ENVOY_DELIVERY_BROKER_ACCOUNT_TOKEN_FILE=" + brokerFile,
		"ENVOY_DELIVERY_PRIVACY_URL=" + dispatch.URL,
		"ENVOY_DELIVERY_PRIVACY_ACCOUNT_TOKEN_FILE=" + privacyFile,
		"NATS_SERVICE_TOKEN_FILE=" + natsFile,
	}
	start := func(t *testing.T, extra ...string) string {
		t.Helper()
		// No connection should be attempted: broker open precedes NATS startup.
		p := startEdgeListenerProcess(t, binary, "nats://127.0.0.1:1", "edge-startup-delivery-broker", dispatch.URL,
			append(append([]string(nil), env...), extra...)...)
		p.WaitExit(t, "startup authentication")
		if got := p.Cmd.ProcessState.ExitCode(); got != 1 {
			t.Fatalf("edge exit code %d, want 1:\n%s", got, p.Output.String())
		}
		return p.Output.String()
	}
	assertNoRequests := func(t *testing.T) {
		t.Helper()
		select {
		case call := <-calls:
			t.Fatalf("refused edge config still attempted broker HTTP: %s %s", call.method, call.path)
		default:
		}
		select {
		case <-privacyCalls:
			t.Fatal("edge sent an HTTP request to Dispatch during publisher admission")
		default:
		}
	}
	for _, setting := range []string{
		"ENVOY_AGENT_SECRETS_URL=" + broker.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + brokerFile,
		"ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE=fixture",
		"ENVOY_WEBHOOKS=github",
	} {
		name, _, _ := strings.Cut(setting, "=")
		t.Run(name, func(t *testing.T) {
			output := start(t, setting)
			if !strings.Contains(output, name) || !strings.Contains(output, "admits only Dispatch personal agent tokens and serves no webhook") {
				t.Fatalf("edge did not reject conflicting %s:\n%s", name, output)
			}
			assertNoRequests(t)
		})
	}

	output := start(t)
	select {
	case call := <-calls:
		if call.method != http.MethodPost || call.path != "/v1/internal/delivery/admission" || call.operation != "open" {
			t.Fatalf("edge contacted broker at %s %s for %q, want POST /v1/internal/delivery/admission for open", call.method, call.path, call.operation)
		}
		if call.authorization != "Bearer "+brokerToken || call.nats != natsToken {
			t.Fatal("edge did not use distinct broker HTTP and NATS audience credentials for publisher admission")
		}
	default:
		t.Fatalf("edge never reached outbound publisher admission with delivery-only settings:\n%s", output)
	}
	if !strings.Contains(output, "the broker did not admit this listener's public delivery publisher:") {
		t.Fatalf("edge did not stop on the broker's explicit refusal:\n%s", output)
	}
	assertNoRequests(t)
}

func TestEdgeDeliveryBrokerSettingsAreModeSpecificAndComplete(t *testing.T) {
	t.Parallel()
	const (
		brokerURL   = "ENVOY_DELIVERY_BROKER_URL"
		brokerFile  = "ENVOY_DELIVERY_BROKER_ACCOUNT_TOKEN_FILE"
		privacyURL  = "ENVOY_DELIVERY_PRIVACY_URL"
		privacyFile = "ENVOY_DELIVERY_PRIVACY_ACCOUNT_TOKEN_FILE"
		natsFile    = "NATS_SERVICE_TOKEN_FILE"
	)
	for _, row := range []struct {
		name, key, value, want string
		shared                 bool
	}{
		{name: "missing broker origin", key: brokerURL, want: brokerURL},
		{name: "missing broker file", key: brokerFile, want: brokerFile},
		{name: "missing privacy origin", key: privacyURL, want: privacyURL},
		{name: "missing privacy file", key: privacyFile, want: privacyFile},
		{name: "missing NATS file", key: natsFile, want: natsFile},
		{name: "reused privacy file", key: privacyFile, value: "/tokens/broker", want: "separate"},
		{name: "reused NATS file", key: natsFile, value: "/tokens/broker", want: "separate"},
		{name: "non-loopback HTTP", key: brokerURL, value: "http://broker.example", want: "origin"},
		{name: "missing host", key: brokerURL, value: "https://:443", want: "origin"},
		{name: "userinfo", key: brokerURL, value: "https://username@broker.example", want: "origin"},
		{name: "path", key: brokerURL, value: "https://broker.example/other", want: "origin"},
		{name: "query", key: brokerURL, value: "https://broker.example?x=y", want: "origin"},
		{name: "empty query", key: brokerURL, value: "https://broker.example?", want: "origin"},
		{name: "fragment", key: brokerURL, value: "https://broker.example#x", want: "origin"},
		{name: "empty fragment", key: brokerURL, value: "https://broker.example#", want: "origin"},
		{name: "shared refuses broker file alone", key: brokerURL, shared: true, want: brokerFile},
		{name: "shared refuses broker origin alone", key: brokerFile, shared: true, want: brokerURL},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{
				brokerURL:   "https://broker.example/",
				brokerFile:  "/tokens/broker",
				privacyURL:  "https://dispatch.example",
				privacyFile: "/tokens/privacy",
				natsFile:    "/tokens/nats",
			}
			env[row.key] = row.value
			getenv := func(key string) string { return env[key] }
			shared := listenerBrokerConfig{
				BrokerURL:        "https://shared-broker.example",
				AccountTokenFile: "/tokens/shared",
			}
			client, err := resolveDeliveryBroker(getenv, !row.shared, shared)
			if client != nil || err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("got client=%t, err=%v; want no client and a refusal naming %q", client != nil, err, row.want)
			}
		})
	}
}

func TestDeliveryBrokerWithoutEdgeDeliverySettings(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "NATS_SERVICE_TOKEN_FILE" {
			return "/tokens/nats"
		}
		return ""
	}
	shared := listenerBrokerConfig{
		BrokerURL:        "https://shared-broker.example/",
		AccountTokenFile: "/tokens/shared",
	}
	if client, err := resolveDeliveryBroker(getenv, true, shared); client != nil || err != nil {
		t.Fatalf("edge with no delivery settings: got client=%t, err=%v; want neither", client != nil, err)
	}
	if client, err := resolveDeliveryBroker(getenv, false, shared); err != nil || client == nil || client.origin != "https://shared-broker.example" {
		t.Fatalf("shared listener did not retain its general broker: client=%t, err=%v", client != nil, err)
	}
}
