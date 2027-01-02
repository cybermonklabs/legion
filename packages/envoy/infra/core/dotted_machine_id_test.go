package core_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestADottedMachineIDIsOneTokenOfItsListenersCallsToTheRoleService(t *testing.T) {
	t.Parallel()
	const machineID, token = "host.example.internal", "host_example_internal"
	require.NoError(t, core.CheckMachineID("machineId", machineID))
	require.NoError(t, core.ListenerConfig{MachineID: machineID, Port: core.DefaultListenerPort}.Check())

	scope, err := natsgrant.RoleListenerScope(machineID, true, nil)
	require.NoError(t, err)
	rights, err := natsgrant.RoleListener(machineID, scope)
	require.NoError(t, err)
	require.NotEmpty(t, rights.Publish)
	for _, entry := range append(rights.Publish, rights.Subscribe...) {
		require.Contains(t, strings.Split(entry, "."), token, entry)
	}
	for name, grant := range map[string]core.Permissions{
		"listener": core.ListenerPermissions(machineID), "webhook listener": core.WebhookListenerPermissions(machineID),
	} {
		require.Subset(t, grant.Publish.Allow, rights.Publish, name)
		require.Subset(t, grant.Subscribe.Allow, rights.Subscribe, name)
	}
}
