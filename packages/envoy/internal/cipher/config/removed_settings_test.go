package config

import (
	"strings"
	"testing"
)

func TestTheSettingsOfTheListenersWakesAreRefusedNamingTheWakeLane(t *testing.T) {
	for name, value := range map[string]string{
		"BROKER_ENVOY_URL":                "https://listener.example",
		"BROKER_ENVOY_ACCOUNT_TOKEN_FILE": "/var/run/secrets/tokens/envoy",
		"BROKER_ENVOY_TOKEN":              "shared",
		"BROKER_ENVOY_TOKEN_FILE":         "/run/token",
	} {
		t.Run(name, func(t *testing.T) {
			e := validEnv()
			e[name] = value
			_, err := Load(env(e))
			if err == nil || !strings.HasPrefix(err.Error(), name+" is removed; ") {
				t.Fatalf("Load(%s set) = %v; want a refusal that names it", name, err)
			}
			for _, setting := range []string{"BROKER_ENVOY_WAKE_LANE", "BROKER_ENVOY_WAKE_TOKEN_FILE"} {
				if !strings.Contains(err.Error(), setting) {
					t.Errorf("the refusal of %s is %q; want it to name %s", name, err, setting)
				}
			}
		})
	}
}

func TestTheSettingsOfTheProjectRepositoriesAreRefused(t *testing.T) {
	for name, value := range map[string]string{
		"BROKER_PROJECT_REPOSITORIES_URL":        "http://dispatch.internal.example:8766",
		"BROKER_PROJECT_REPOSITORIES_TOKEN_FILE": "/var/run/secrets/dispatch-repositories/token",
	} {
		t.Run(name, func(t *testing.T) {
			e := validEnv()
			e[name] = value
			if _, err := Load(env(e)); err == nil || !strings.HasPrefix(err.Error(), name+" is removed; ") {
				t.Fatalf("Load(%s set) = %v; want a refusal that names it", name, err)
			}
		})
	}
}
