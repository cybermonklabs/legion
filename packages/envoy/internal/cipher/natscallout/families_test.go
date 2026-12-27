package natscallout

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestServiceFamilyDeniesKeepRoleProfilesSeparate(t *testing.T) {
	for _, row := range []struct {
		kind           config.NATSServiceKind
		fence, binding bool
	}{
		{config.NATSListener, true, true},
		{config.NATSWebhookListener, true, true},
		{config.NATSDispatch, true, false},
		{config.NATSRoleStorage, true, false},
		{config.NATSRoleRPC, false, false},
		{config.NATSEdgeListener, false, false},
	} {
		grant := serviceGrant(config.NATSService{Kind: row.kind, MachineID: "listener-a", AllProjects: true, Projects: []string{"INFRA"}})
		require.Equal(t, !row.fence, natsgrant.PassesFamily(grant, "notifications.envoy.kept.fence.>"), row.kind)
		require.Equal(t, !row.binding, natsgrant.PassesFamily(grant, "notifications.envoy.kept.binding.>"), row.kind)
	}
}

func TestConfiguredConsumerDeniesRespectServiceOwner(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"listener-a", "listener-b"})
	require.NoError(t, err)
	entry := config.NATSService{Kind: config.NATSListener, MachineID: "listener-a", AllProjects: true}
	grant := protectedServiceGrant(entry, pc)
	require.False(t, natsgrant.PassesFamily(grant, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-listener-a"))
	require.True(t, natsgrant.PassesFamily(grant, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-listener-b"))
	require.Equal(t, serviceGrant(entry), protectedServiceGrant(entry, nil))
}
