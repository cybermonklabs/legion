package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const actorConfigExample = `
api_address: https://substrate.example.test
atespace: legion-example
issue_template: issue
controller_template: controller
start_token_namespace: actor-start-token
egress:
  daemon_stream: daemon.example.test:13370
  envoy_wss: messages.example.test
  envoy_listener: listener.example.test
  dispatch: dispatch.example.test
  session_front_door: sessions.example.test
  model_gateway: model.example.test
  spend_relay: spend.example.test
  cipher_api: cipher.example.test
  cipher_airlock: airlock.example.test
  github: github.com
  cipher_bootstrap: signup.example.test
  cipher_audience: cipher-bootstrap
`

func TestActorConfigurationDefaultAndExactEgress(t *testing.T) {
	for _, tc := range []struct {
		label, from, to string
		valid           bool
	}{
		{label: "default", valid: true},
		{label: "wildcard", from: "daemon.example.test:13370", to: "'*.example.test'"},
		{label: "overlapping TLS inspection", from: "signup.example.test", to: "dispatch.example.test"},
		{label: "direct database", from: "sessions.example.test", to: "sessions.example.test:5432"},
		{label: "unencrypted API", from: "https://substrate", to: "http://substrate"},
		{label: "unknown key", from: "cipher_api:", to: "database:"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			text := actorConfigExample
			if tc.from != "" {
				text = strings.Replace(text, tc.from, tc.to, 1)
			}
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
				t.Fatal(err)
			}
			a, err := readActors(doc.Content[0])
			if tc.valid {
				if err != nil || a.QuietMinutes != 10 {
					t.Fatalf("config=%+v, err=%v, want ten quiet minutes", a, err)
				}
			} else if err == nil {
				t.Fatal("unsafe actor configuration was accepted")
			}
		})
	}
}
