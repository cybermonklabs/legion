package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func noSettings(string) (string, bool) { return "", false }

func TestTheMainConnectionTellsWhetherThisListenerReadsWhoServesARole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, setting, value, want string }{
		{"a fixed key of the hub, or none", "", "", "envoy-listener host-1 role-rules=1 role-keys=no"},
		{"a token file", bus.ServiceTokenFileEnvVar, "/run/token", "envoy-listener host-1 role-rules=1 role-keys=yes"},
		{"a Google identity", bus.ServiceGoogleAudienceEnvVar, "hub.example", "envoy-listener host-1 role-rules=1 role-keys=yes"},
		{"an empty setting", bus.ServiceTokenFileEnvVar, "", "envoy-listener host-1 role-rules=1 role-keys=no"},
	} {
		got := listenerConnectionName("host-1", func(key string) (string, bool) { return row.value, key == row.setting })
		if got != row.want {
			t.Errorf("%s: the connection is named %q, want %q", row.name, got, row.want)
		}
	}
}
