package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func routedCapture(t *testing.T, inputs ...string) (code int, requests int64, stderr string) {
	t.Helper()
	var asked atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer api.Close()
	config, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": "ambient",
		"clusters": []any{map[string]any{"name": "one", "cluster": map[string]any{"server": api.URL}}},
		"contexts": []any{
			map[string]any{"name": "ambient", "context": map[string]any{"cluster": "one", "user": "reader"}},
			map[string]any{"name": "hub", "context": map[string]any{"cluster": "one", "user": "reader"}},
		},
		"users": []any{map[string]any{"name": "reader", "user": map[string]any{}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(file, config, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", file)
	t.Setenv("ENVOY_AUTH_SERVICES", "envoy-broker")
	args := []string{
		"streams", "update", "--barrier-capture", "--hold", "example-hold", "--reason", "capture the barrier",
		"--auth-floor", strings.Repeat("f", 40), "--broker-url", api.URL, "--token-file", os.DevNull,
		"--verify-keys", "no-key", "--signing-key-secret", "projects/example/secrets/hold", "--nats", "nats://127.0.0.1:1",
	}
	var out, diagnostics bytes.Buffer
	code = run(t.Context(), append(args, inputs...), &out, &diagnostics, noStore(t), noHub(t), noStack(t))
	return code, asked.Load(), diagnostics.String()
}

func TestAuthRoutingCommandRefusesMissingContextBeforeAnyRequest(t *testing.T) {
	for _, c := range []struct {
		name, route string
		want        int
	}{
		{"a named context", `{"deployment":"envoy-broker","namespace":"example-broker","context":"hub"}`, 1},
		{"no context", `{"deployment":"envoy-broker","namespace":"example-broker"}`, 2},
		{"a null context", `{"deployment":"envoy-broker","namespace":"example-broker","context":null}`, 2},
		{"an empty context", `{"deployment":"envoy-broker","namespace":"example-broker","context":""}`, 2},
		{"an absent context", `{"deployment":"envoy-broker","namespace":"example-broker","context":"elsewhere"}`, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, requests, stderr := routedCapture(t, "--auth-deployment", "example-broker/envoy-broker", "--auth-target", c.route)
			if code != c.want || requests != 0 {
				t.Errorf("exit %d after %d requests, want exit %d after none; stderr %q", code, requests, c.want, stderr)
			}
			if c.want == 2 && (!strings.Contains(stderr, "--auth-target") || !strings.Contains(stderr, "context")) {
				t.Errorf("routing refusal does not name --auth-target and context: %q", stderr)
			}
		})
	}
}

func TestAuthRoutingCommandRefusesMissingExpectedMembersBeforeAnyRequest(t *testing.T) {
	ordinary := []string{"--auth-deployment", "example-broker/envoy-broker"}
	members := func(list string) []string { return []string{"--auth-placement-members", list} }
	for _, c := range []struct {
		name   string
		inputs []string
		want   int
		input  string
	}{
		{"each inventory routed", slices.Concat(ordinary, members("envoy-broker")), 1, ""},
		{"no placement inventory", ordinary, 2, "--auth-placement-members"},
		{"a missing pre-step6 cipherd route", slices.Concat(ordinary, members("envoy-broker,cipherd")), 2, "cipherd"},
		{"no ordinary selector", members("envoy-broker"), 2, "--auth-deployment"},
		{"an ordinary selector with no route", slices.Concat([]string{"--auth-deployment", "example-cipher/cipherd"}, members("envoy-broker")), 2, "--auth-deployment"},
		{"a malformed ordinary selector", slices.Concat([]string{"--auth-deployment", "envoy-broker"}, members("envoy-broker")), 2, "--auth-deployment"},
		{"an ambiguous ordinary selector", slices.Concat(ordinary, members("envoy-broker"),
			[]string{"--auth-target", `{"deployment":"envoy-broker","namespace":"example-broker","context":"ambient"}`}), 2, "--auth-deployment"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, requests, stderr := routedCapture(t, slices.Concat(c.inputs, []string{
				"--paused-consumer-floor", strings.Repeat("f", 40),
				"--auth-target", `{"deployment":"envoy-broker","namespace":"example-broker","context":"hub"}`,
			})...)
			if code != c.want || requests != 0 {
				t.Errorf("exit %d after %d requests, want exit %d after none; stderr %q", code, requests, c.want, stderr)
			}
			if c.input != "" && !strings.Contains(stderr, c.input) {
				t.Errorf("routing refusal does not name %s: %q", c.input, stderr)
			}
		})
	}
}
