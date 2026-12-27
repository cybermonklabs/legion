package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheReportSettingsNameADispatchAndOneIdentity(t *testing.T) {
	t.Parallel()
	const url, file, audience = "ENVOY_DISPATCH_URL", "ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE", "ENVOY_DISPATCH_GOOGLE_AUDIENCE"
	for _, row := range []struct {
		name       string
		env        map[string]string
		configured bool
		names      []string
	}{
		{"none", nil, false, nil},
		{"white space alone", map[string]string{url: " ", file: "\t"}, false, nil},
		{"a token file", map[string]string{url: " https://dispatch.example ", file: "/var/run/secrets/dispatch/token"}, true, nil},
		{"a Google audience", map[string]string{url: "http://dispatch.dispatch.svc:8080", audience: "dispatch"}, true, nil},
		{"no identity", map[string]string{url: "https://dispatch.example"}, false, []string{file, audience}},
		{"a token file and no URL", map[string]string{file: "/var/run/secrets/dispatch/token"}, false, []string{url}},
		{"a Google audience and no URL", map[string]string{audience: "dispatch"}, false, []string{url}},
		{"both identities", map[string]string{url: "https://dispatch.example", file: "/token", audience: "dispatch"}, false, []string{file, audience}},
		{"a URL with no scheme", map[string]string{url: "dispatch.example", file: "/token"}, false, []string{url}},
		{"a URL with a credential", map[string]string{url: "https://user:hunter2@dispatch.example", file: "/token"}, false, []string{url}},
		{"a URL with a query", map[string]string{url: "https://dispatch.example?token=hunter2", file: "/token"}, false, []string{url}},
	} {
		config, err := resolveDeliveryReportConfig(func(name string) string { return row.env[name] })
		if (err != nil) != (len(row.names) > 0) || config.configured() != row.configured {
			t.Errorf("%s: configured %t, %v; want configured %t and a refusal naming %v", row.name, config.configured(), err, row.configured, row.names)
			continue
		}
		for _, name := range row.names {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("%s: the refusal %q does not name %s", row.name, err, name)
			}
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the refusal %q prints the credential", row.name, err)
		}
	}
}

func TestAnEdgeListenerRefusesToStartWithNoWayToReport(t *testing.T) {
	t.Parallel()
	broker := []string{
		"ENVOY_AGENT_SECRETS_URL=http://broker.example",
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=/var/run/secrets/broker/token",
		"ENVOY_PUBLIC_URL=https://edge.example",
	}
	for _, row := range []struct {
		name     string
		settings []string
		names    []string
	}{
		{"nothing", nil, []string{"ENVOY_DISPATCH_URL", "ENVOY_EDGE_PROJECTS"}},
		{"no identity", []string{"ENVOY_DISPATCH_URL=https://dispatch.example"}, []string{"ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE", "ENVOY_DISPATCH_GOOGLE_AUDIENCE", "ENVOY_EDGE_PROJECTS"}},
		{"no URL", []string{"ENVOY_DISPATCH_GOOGLE_AUDIENCE=dispatch"}, []string{"ENVOY_DISPATCH_URL", "ENVOY_EDGE_PROJECTS"}},
		{"both settings", []string{"ENVOY_DISPATCH_URL=https://dispatch.example", "ENVOY_DISPATCH_GOOGLE_AUDIENCE=dispatch"}, nil},
	} {
		env := append(append([]string{}, broker...), row.settings...)
		err := validateEdgeMode([]string{"PRIV"}, env)
		if (err != nil) != (len(row.names) > 0) {
			t.Errorf("%s: an edge listener starts with %v; want a refusal naming %v", row.name, err, row.names)
			continue
		}
		for _, name := range row.names {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("%s: the refusal %q does not name %s", row.name, err, name)
			}
		}
		if err := validateEdgeMode(nil, row.settings); err != nil {
			t.Errorf("%s: a listener that is no edge listener is refused by the edge rule: %v", row.name, err)
		}
	}
}

func TestHealthSaysWhetherTheListenerCanReport(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		config deliveryReportConfig
		want   string
	}{
		{deliveryReportConfig{}, `false`},
		{deliveryReportConfig{url: "https://dispatch.example", googleAudience: "dispatch"}, `true`},
	} {
		for _, answer := range []healthAnswer{
			{http.StatusOK, listenerwire.Health{Status: listenerwire.HealthHealthy}},
			{http.StatusServiceUnavailable, listenerwire.Health{Status: listenerwire.HealthUnhealthy, Error: "nats unavailable"}},
		} {
			recorder := httptest.NewRecorder()
			writeHealth(recorder, answer, row.config.health)
			var body map[string]json.RawMessage
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode /healthz %s: %v", recorder.Body, err)
			}
			if got := string(body["delivery_reports"]); got != row.want || recorder.Code != answer.code {
				t.Errorf("/healthz answers %d with delivery_reports %s, want %d and %s", recorder.Code, got, answer.code, row.want)
			}
		}
	}
}
