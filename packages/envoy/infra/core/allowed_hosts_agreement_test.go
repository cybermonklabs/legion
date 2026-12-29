package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
)

var (
	refusedAllowedHosts = []string{
		"hub.internal.example:9020", "http://hub.internal.example", "hub.internal.example/v1",
		"[2001:db8::1]:9020", ".", "hub.internal.example]", "::1]", "-hub.internal.example",
		"hub_name", "*", "192.0.2.10:9020", "192.0.2.10:", "cafe:80", "dead.beef:443", "1:2",
		"[192.0.2.10]", "[cafe]", "[abc.def]", "cafe:9020", "a:b",
	}
	acceptedAllowedHosts        = []string{"Hub.Internal.Example.", "192.0.2.7", "[2001:db8::1]"}
	coreOnlyRefusedAllowedHosts = []string{" hub.internal.example ", ""}
)

func TestCoreAndTheListenerAgreeOnAnAllowedHost(t *testing.T) {
	t.Parallel()
	type agreement struct {
		entry           string
		listenerRefuses bool
		coreRefuses     bool
	}
	var rows []agreement
	for _, entry := range refusedAllowedHosts {
		rows = append(rows, agreement{entry: entry, listenerRefuses: true, coreRefuses: true})
	}
	for _, entry := range acceptedAllowedHosts {
		rows = append(rows, agreement{entry: entry})
	}
	for _, entry := range coreOnlyRefusedAllowedHosts {
		rows = append(rows, agreement{entry: entry, coreRefuses: true})
	}
	for _, row := range rows {
		t.Run(row.entry, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{
				"ENVOY_MACHINE_ID":    "test-machine",
				"NATS_URLS":           "nats://127.0.0.1:4222",
				"ENVOY_ALLOWED_HOSTS": row.entry,
			}
			_, loadErr := config.LoadFrom(core.DefaultListenerPort, func(key string) (string, bool) {
				value, ok := env[key]
				return value, ok
			})

			checkErr := core.ListenerConfig{
				MachineID:    "test-machine",
				Port:         core.DefaultListenerPort,
				AllowedHosts: []string{row.entry},
			}.Check()

			require.Equal(t, row.listenerRefuses, loadErr != nil, "the listener's config loader answered %v", loadErr)
			require.Equal(t, row.coreRefuses, checkErr != nil, "core's Check answered %v", checkErr)
			if loadErr != nil {
				require.Error(t, checkErr,
					"the listener refused %q with %v and core's Check accepted it", row.entry, loadErr)
			}
			if row.coreRefuses {
				requireInputError(t, checkErr, "allowedHosts", row.entry)
			}
		})
	}
}
