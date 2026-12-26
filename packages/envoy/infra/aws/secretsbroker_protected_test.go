package aws_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/nats"
)

func TestSecretsBrokerRendersConfiguredProtectedInventory(t *testing.T) {
	args := natsBrokerArgs()
	args.ProtectedConsumers = &nats.ProtectedConsumersArgs{Projects: []string{"INFRA", "AB2"}, ListenerMachineIDs: []string{"example-machine"}}
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	env := renderedTaskOf(t, children, "agent-secrets-broker-task").env("agent-secrets-broker")
	require.Equal(t, "INFRA,AB2", env["BROKER_NATS_LEGION_PROJECTS"])
	require.Equal(t, "example-machine", env["BROKER_NATS_LISTENER_MACHINE_IDS"])
	args.ProtectedConsumers.ListenerMachineIDs = []string{"other-machine"}
	_, err = runDefaultBroker(t, args)
	require.ErrorContains(t, err, "protectedConsumers.listenerMachineIds")
}
