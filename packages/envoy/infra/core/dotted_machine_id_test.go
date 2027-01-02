package core_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestADottedMachineIDIsOneTokenOfItsListenersCallsToTheRoleService(t *testing.T) {
	t.Parallel()
	const machineID = "host.example.internal"
	named := func(token string) bool {
		return strings.HasPrefix(token, "host") && strings.HasSuffix(token, "internal")
	}
	require.NoError(t, core.CheckMachineID("machineId", machineID))
	require.NoError(t, core.ListenerConfig{MachineID: machineID, Port: core.DefaultListenerPort}.Check())

	scope, err := natsgrant.RoleListenerScope(machineID, true, nil)
	require.NoError(t, err)
	rights, err := natsgrant.RoleListener(machineID, scope)
	require.NoError(t, err)
	require.NotEmpty(t, rights.Publish)
	for _, entry := range append(rights.Publish, rights.Subscribe...) {
		require.True(t, slices.ContainsFunc(strings.Split(entry, "."), named), entry)
	}
	for name, grant := range map[string]core.Permissions{
		"listener": core.ListenerPermissions(machineID), "webhook listener": core.WebhookListenerPermissions(machineID),
	} {
		require.Subset(t, grant.Publish.Allow, rights.Publish, name)
		require.Subset(t, grant.Subscribe.Allow, rights.Subscribe, name)
	}
}
