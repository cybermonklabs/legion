package main

import (
	"slices"
	"strings"
	"testing"
)

// eventSettings reads the bus's servers, the runner's token file and its project token, and
// refuses by name where one is missing: a runner that published nothing would leave the merge bot
// waiting for events that never come.
func TestEventSettingsReadTheBusAndRefuseAMissingOne(t *testing.T) {
	t.Parallel()
	whole := map[string]string{
		"NATS_URLS":                        "nats://one.internal.example:4222, nats://two.internal.example:4222",
		"MERGE_BOT_RUNNER_NATS_TOKEN_FILE": "/var/run/secrets/nats/token",
		"MERGE_BOT_RUNNER_PROJECT_TOKEN":   "infra",
		"ENVOY_NATS_SOCKS5_PROXY":          "socks5://proxy.internal.example:1080",
	}
	read := func(env map[string]string) func(string) string {
		return func(name string) string { return env[name] }
	}
	s, err := eventSettings(read(whole))
	if err != nil {
		t.Fatalf("the whole environment was refused: %v", err)
	}
	if !slices.Equal(s.URLs, []string{"nats://one.internal.example:4222", "nats://two.internal.example:4222"}) {
		t.Errorf("the servers are %q, want both of NATS_URLS, trimmed", s.URLs)
	}
	if s.TokenFile != whole["MERGE_BOT_RUNNER_NATS_TOKEN_FILE"] || s.ProjectToken != "infra" || s.Proxy != whole["ENVOY_NATS_SOCKS5_PROXY"] {
		t.Errorf("the settings are %+v, want the environment's token file, project token and proxy", s)
	}
	for _, name := range []string{"NATS_URLS", "MERGE_BOT_RUNNER_NATS_TOKEN_FILE", "MERGE_BOT_RUNNER_PROJECT_TOKEN"} {
		env := map[string]string{}
		for key, value := range whole {
			if key != name {
				env[key] = value
			}
		}
		_, err := eventSettings(read(env))
		if err == nil || !strings.Contains(err.Error(), name+" is required") {
			t.Errorf("without %s the settings answered %v, want a refusal naming it", name, err)
		}
	}
	// The proxy is the one setting a deployment may leave out: a bus the runner reaches directly.
	without := map[string]string{}
	for key, value := range whole {
		if key != "ENVOY_NATS_SOCKS5_PROXY" {
			without[key] = value
		}
	}
	if s, err := eventSettings(read(without)); err != nil || s.Proxy != "" {
		t.Errorf("without a proxy the settings answered %+v, %v; want no proxy and no refusal", s, err)
	}
}
