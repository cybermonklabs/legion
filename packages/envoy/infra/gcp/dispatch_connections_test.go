package gcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The component's copy of the connection inventory must change when the server's table changes.
func TestDispatchConnectionsPerPodIsTheServers(t *testing.T) {
	t.Parallel()
	require.Equal(t, store.ConnectionsPerProcess, dispatchConnectionsPerPod,
		"dispatchConnectionsPerPod must be envoy-dispatch's store.ConnectionsPerProcess")
	server := store.PoolTable()
	require.Len(t, dispatchPoolTable, len(server))
	for i, row := range &dispatchPoolTable {
		want := server[i]
		require.Equal(t, want.Name, row.name, "pool row %d", i)
		require.Equal(t, want.Roles, row.roles, row.name)
		require.Equal(t, want.Configurable, row.configurable, row.name)
		require.Equal(t, want.Setting, row.setting, row.name)
		require.Equal(t, want.Default, row.defaultSize, row.name)
		require.Equal(t, want.Floor, row.floor, row.name)
	}

	for _, word := range []string{"api", "rooms", "worker", "api,rooms", "api,worker", "rooms,worker", "all"} {
		mask, err := roles.Parse(word)
		require.NoError(t, err)
		require.Equal(t, store.LeaseCallersFor(mask), leaseCallersFor(mask), word)
		require.Equal(t, store.ConnectionsFor(mask, store.PoolSizes{}), dispatchRoleDemand(mask, nil), word)
	}
	for _, mask := range []roles.Set{roles.Of(roles.API, roles.Rooms), roles.Of(roles.Worker), roles.All} {
		t.Run(mask.String(), func(t *testing.T) {
			for i, row := range &dispatchPoolTable {
				if !row.configurable || mask&row.roles == 0 {
					continue
				}
				t.Run(row.setting, func(t *testing.T) {
					size := server[i].DefaultFor(mask) + 1
					var sizes DispatchPoolSizesArgs
					*row.field(&sizes) = &size
					require.Equal(t, store.ConnectionsFor(mask, store.PoolSizes(sizes)), dispatchRoleDemand(mask, &sizes))
				})
			}
		})
	}
}
