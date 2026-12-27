package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestHubProtectedInventoryRetainsOwnDurableAndDeniesOtherListener(t *testing.T) {
	args := exampleArgs()
	args.ProtectedConsumers = &nats.ProtectedConsumersArgs{Projects: []string{"INFRA"}, ListenerMachineIDs: []string{"example-hub", "example-dispatch", "example-listener-a", "other-listener"}}
	text, err := gcp.NatsHubAuthConf(args)
	require.NoError(t, err)
	users, err := core.ConfUsers([]byte(text))
	require.NoError(t, err)
	found := false
	for _, user := range users {
		if user.Name != "example-hub" {
			continue
		}
		found = true
		grant := natsgrant.Permissions{Publish: user.Publish.Allow, PublishDeny: user.Publish.Deny}
		require.False(t, natsgrant.PassesFamily(grant, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-example-hub"))
		require.True(t, natsgrant.PassesFamily(grant, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-other-listener"))
		require.False(t, natsgrant.PassesFamily(grant, "notifications.envoy.kept.binding.>"))
	}
	require.True(t, found)
	args.ProtectedConsumers.ListenerMachineIDs = []string{"other-listener"}
	_, err = gcp.NatsHubAuthConf(args)
	require.ErrorContains(t, err, "protectedConsumers.listenerMachineIds")
}
