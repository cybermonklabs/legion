package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRoleProfilesUseDistinctConnectUsersWithoutCombiningEntries(t *testing.T) {
	const account = "system:serviceaccount:example-ns:role-service"
	services, err := ParseNATSServices("role-service-rpc/-/*="+account+" role-service-storage/-/*="+account+" daemon/-/*="+account, noIssuers)
	require.NoError(t, err)
	require.Len(t, services, 3)
	require.Equal(t, NATSRoleRPC, services[0].Kind)
	require.Equal(t, "role-rpc", services[0].User())
	require.Equal(t, NATSRoleStorage, services[1].Kind)
	require.Equal(t, "role-storage", services[1].User())
	require.Equal(t, "service", services[2].User())
	for _, entry := range services {
		require.True(t, entry.AllProjects)
		require.Empty(t, entry.MachineID)
		require.Equal(t, account, entry.Account.Address)
	}
}

func TestRoleProfilesRejectDuplicateUsersAndInvalidScope(t *testing.T) {
	const account = "system:serviceaccount:example-ns:role-service"
	for _, kind := range []string{"role-service-rpc", "role-service-storage"} {
		t.Run(kind, func(t *testing.T) {
			entry := kind + "/-/*=" + account
			_, err := ParseNATSServices(entry+" "+entry, noIssuers)
			require.ErrorContains(t, err, "one account connects as one service for each CONNECT user")
			for _, raw := range []string{kind + "/-/-=" + account, kind + "/machine/*=" + account, kind + "/-/PRIV=" + account} {
				_, err := ParseNATSServices(raw, noIssuers)
				require.Error(t, err, raw)
			}
		})
	}
	_, err := ParseNATSServices("listener/m/*="+account+" daemon/-/*="+account, noIssuers)
	require.Error(t, err)
}
