package config

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAnIntakeReceiverServiceTakesNoMachineAndAllProjects(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:intake-receiver"
	services, err := ParseNATSServices("intake-receiver/-/*="+account, noIssuers)
	require.NoError(t, err)
	require.Len(t, services, 1)
	require.Equal(t, NATSIntakeReceiver, services[0].Kind)
	require.Empty(t, services[0].MachineID)
	require.True(t, services[0].AllProjects)
	for _, entry := range []string{"intake-receiver/machine/*=", "intake-receiver/-/-=", "intake-receiver/-/PROJ="} {
		_, err := ParseNATSServices(entry+account, noIssuers)
		require.ErrorContains(t, err, "BROKER_NATS_SERVICES")
	}
}
