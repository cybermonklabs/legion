package topology

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// create:all passes over the role service's stores on the native servers, and a run that lacks one names the
// command that gives up the group's leases and its stores together. A store made again alone would hold none
// of the group's leases while its other stores still do.
func TestCreateAllPassesOverTheStoresOfTheRoleServicesGroup(t *testing.T) {
	t.Parallel()
	var native []string
	for _, stream := range natsgrant.RoleServiceStores() {
		servers, err := topology.ServersOf(stream)
		require.NoError(t, err)
		row := []topology.Store{{Stream: &nats.StreamConfig{Name: stream}}}
		all := &lostRun{word: createWord{all: true}, stores: row}
		named := &lostRun{word: createWord{names: []string{storeName(row[0])}}, stores: row}
		require.Equal(t, servers == topology.LogServers, all.covers(stream, ""), stream)
		require.True(t, named.covers(stream, ""), stream)
		if servers == topology.NativeServers {
			native = append(native, stream)
		}
	}
	require.Len(t, native, 7)
	require.True(t, slices.Contains(native, "KV_envoy_role_leases"))

	repair := missingRepair(nil, "KV_envoy_role_leases")
	require.Contains(t, repair, "envoy-role-service change-group --leases-lost --store-lost")
	require.NotContains(t, repair, createWordPrefix)
}
