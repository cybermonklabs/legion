package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(*testing.T){
	"DISPATCH_DECISION_MODEL": func(t *testing.T) {
		if cfg := resolveWith(t, decisionEnvironment(nil)).Decision; cfg.Model != "jev-latest" {
			t.Fatalf("decision model = %q", cfg.Model)
		}
	},
	"DISPATCH_DECISION_MODEL_ENDPOINT": func(t *testing.T) {
		if cfg := resolveWith(t, decisionEnvironment(nil)).Decision; cfg.Endpoint != "https://decide.example" {
			t.Fatalf("decision endpoint = %q", cfg.Endpoint)
		}
	},
	"DISPATCH_DECISION_MODEL_TOKEN_FILE": func(t *testing.T) {
		if cfg := resolveWith(t, decisionEnvironment(nil)).Decision; cfg.TokenFile != "/var/run/secrets/decision/token" {
			t.Fatalf("decision token file = %q", cfg.TokenFile)
		}
	},
})
