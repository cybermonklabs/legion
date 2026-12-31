package core

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Production code leaves the database store implementation out of the infrastructure
// binaries. Compare its pool rules with the server implementation here instead.
func TestDispatchPoolRulesMatchTheServer(t *testing.T) {
	t.Parallel()
	require.Equal(t, store.ConnectionsPerProcess, DefaultDispatchConnections)
	server := store.PoolTable()
	require.Len(t, dispatchPoolTable, len(server))
	for i, row := range dispatchPoolTable {
		want := server[i]
		require.Equal(t, want.Name, row.name, "pool row %d", i)
		require.Equal(t, want.Roles, row.roles, row.name)
		require.Equal(t, want.Configurable, row.field != nil, row.name)
		require.Equal(t, want.Setting, row.setting, row.name)
		require.Equal(t, want.Default, row.defaultSize, row.name)
		require.Equal(t, want.Floor, row.floor, row.name)
	}
	for _, name := range []string{"api", "rooms", "worker", "api,rooms", "api,worker", "rooms,worker", "all"} {
		t.Run(name, func(t *testing.T) {
			mask, err := roles.Parse(name)
			require.NoError(t, err)
			require.Equal(t, store.ConnectionsFor(mask, store.PoolSizes{}), DispatchPoolDemand(mask, nil))
			for i, row := range dispatchPoolTable {
				want := server[i]
				require.Equal(t, want.FloorFor(mask), row.floorFor(mask), row.name+" floor")
				require.Equal(t, want.DefaultFor(mask), row.defaultFor(mask), row.name+" default")
				if row.field == nil || mask&row.roles == 0 {
					continue
				}
				var sizes DispatchPoolSizesArgs
				*row.field(&sizes) = new(want.DefaultFor(mask) + 1)
				require.Equal(t, store.ConnectionsFor(mask, store.PoolSizes(sizes)), DispatchPoolDemand(mask, &sizes), row.name)
			}
		})
	}
}

func TestDispatchPoolEnvironmentRendersOnlyOverridesInOrder(t *testing.T) {
	t.Parallel()
	sizes := &DispatchPoolSizesArgs{Shared: new(16), RoomAppends: new(3), EventHorizon: new(2), Leases: new(0)}
	require.Equal(t, []string{
		"DISPATCH_POOL_SIZE_SHARED=16", "DISPATCH_POOL_SIZE_EVENT_HORIZON=2", "DISPATCH_POOL_SIZE_ROOM_APPENDS=3", "DISPATCH_POOL_SIZE_LEASES=0",
	}, DispatchPoolEnvironment(sizes))
	require.Empty(t, DispatchPoolEnvironment(nil))
}

func TestDispatchPoolValidationAppliesRoleSpecificFloors(t *testing.T) {
	t.Parallel()
	worker, api := roles.Of(roles.Worker), roles.Of(roles.API, roles.Rooms)
	require.NoError(t, ValidateDispatchPoolSizes(api, &DispatchPoolSizesArgs{Shared: new(3), Leases: new(0)}, fmt.Errorf))
	require.ErrorContains(t, ValidateDispatchPoolSizes(api, &DispatchPoolSizesArgs{Leases: new(1)}, fmt.Errorf), "has no caller")
	require.ErrorContains(t, ValidateDispatchPoolSizes(worker, &DispatchPoolSizesArgs{Shared: new(8)}, fmt.Errorf), "floor of 9")
	require.ErrorContains(t, ValidateDispatchPoolSizes(worker, &DispatchPoolSizesArgs{Leases: new(49)}, fmt.Errorf), "floor of 50")
	require.ErrorContains(t, ValidateDispatchPoolSizes(worker, &DispatchPoolSizesArgs{Outbox: new(2147483648)}, fmt.Errorf), "maximum of 2147483647")
	require.NoError(t, ValidateDispatchPoolSizes(worker, &DispatchPoolSizesArgs{Shared: new(16)}, fmt.Errorf))
	require.Equal(t, 109, DispatchPoolDemand(worker, &DispatchPoolSizesArgs{Shared: new(16)}))
}
