package gcp

import (
	"slices"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
		t.Run(word, func(t *testing.T) {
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

func TestTheMigrateJobsConnectionsCountInTheBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		step bool
		want int
	}{
		{"off", false, 0},
		{"on", true, store.ConnectionsPerProcess},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, err := newDispatchSettings(&DispatchArgs{
				Hostname:           "example-dispatch",
				Region:             "us-central1",
				EnvoyImage:         "example.invalid/envoy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				CloudSqlProxyImage: "example.invalid/cloud-sql-proxy@sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
				NatsInCluster:      new(true),
				NatsUrl:            pulumi.String("nats://example-hub.envoy.svc.cluster.local:4222"),
				NatsSeedSecret:     pulumi.String("projects/example-project/secrets/example-nats-seed"),
				AllowedNamespaces:  []string{"envoy"},
				MigrateStep:        row.step,
			})
			require.NoError(t, err)
			workloads := slices.Collect(dispatchWorkloads(s, nil))
			require.Len(t, workloads, 1)
			require.Equal(t, row.want, workloads[0].term.MigrateJobConnections)
		})
	}
}
