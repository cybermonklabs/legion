package core_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func TestADottedMachineIDStartsAndDelivers(t *testing.T) {
	t.Parallel()
	const machineID = "host.example.internal"
	require.NoError(t, core.CheckMachineID("machineId", machineID))
	require.NoError(t, core.ListenerConfig{MachineID: machineID, Port: core.DefaultListenerPort}.Check())

	durable, queue := bus.ListenerDurable(machineID), bus.ListenerQueue(machineID)
	require.False(t, strings.ContainsAny(durable, " \t\r\n\f.*>\\/"), "the listener's durable %q is no name NATS takes", durable)
	require.False(t, strings.ContainsAny(queue, " \t\r\n\f.*>"), "the listener's queue group %q is not one token", queue)

	for _, row := range []struct {
		name  string
		grant core.Permissions
	}{
		{"ListenerPermissions", core.ListenerPermissions(machineID)},
		{"ListenerHostPermissions", core.ListenerHostPermissions(machineID)},
		{"HostPermissions", core.HostPermissions(machineID)},
		{"DispatchPermissions", core.DispatchPermissions(machineID)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, entry := range []string{
				"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS." + durable,
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + durable,
				"$JS.ACK.ENVOY_NOTIFICATIONS." + durable + ".>",
			} {
				require.Contains(t, row.grant.Publish.Allow, entry)
			}
			require.Contains(t, row.grant.Subscribe.Allow, "notifications.role.> "+queue)
		})
	}
}
