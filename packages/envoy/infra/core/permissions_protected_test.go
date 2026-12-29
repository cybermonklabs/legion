package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestWithProtectedConsumerDeniesKeepsTheOwnersCallsAndOtherRules(t *testing.T) {
	t.Parallel()
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"gke", "edge-a"})
	require.NoError(t, err)
	before := core.ListenerPermissions("gke")
	got := core.WithProtectedConsumerDenies(before, pc, natsgrant.SessionListenerOwner("gke"))
	require.Contains(t, got.Publish.Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-edge-a")
	require.NotContains(t, got.Publish.Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-gke")
	require.NotContains(t, got.Publish.Deny, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications")
	require.Equal(t, before.Publish.Allow, got.Publish.Allow)
	require.Equal(t, before.Subscribe, got.Subscribe)
	require.Equal(t, core.ListenerPermissions("gke"), before)
	got.Publish.Deny[0] = "changed"
	require.Equal(t, core.ListenerPermissions("gke"), before)
}

func TestWithProtectedConsumerDeniesFailsClosedWithoutAnInventory(t *testing.T) {
	t.Parallel()
	for _, pc := range []*natsgrant.ProtectedConsumers{nil, {}} {
		got := core.WithProtectedConsumerDenies(core.ListenerPermissions("gke"), pc, natsgrant.SessionListenerOwner("gke"))
		require.Contains(t, got.Publish.Deny, ">")
	}
}
