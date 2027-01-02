package gcp

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/roles/rolestest"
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
		if mask.Has(roles.API) {
			requests, _ := store.SharedPartsFor(mask, store.PoolSizes{})
			require.Equal(t, requests, dispatchRequestPoolConnections, "the request pool of %s", word)
		}
		for i, row := range &dispatchPoolTable {
			require.Equal(t, server[i].FloorFor(mask), row.floorFor(mask), "%s floor for %s", row.name, word)
			require.Equal(t, server[i].DefaultFor(mask), row.defaultFor(mask), "%s default for %s", row.name, word)
		}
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

// An entry whose roles include worker counts the background index builds' pool in its shared
// size, set or not, as envoy-dispatch does: a worker entry that sets shared to 16 opens 109
// connections. The control is a demand that keeps a set size as set, 115.
func TestAWorkerEntrysSharedSizeHoldsTheBackgroundIndexBuildsPool(t *testing.T) {
	t.Parallel()
	require.Equal(t, 109, dispatchRoleDemand(rolestest.Of(roles.Worker), &DispatchPoolSizesArgs{Shared: pulumi.IntRef(16)}))
}

func TestTheREADMEsConnectionBaselineFitsCurrentAndRollback(t *testing.T) {
	t.Parallel()
	readme, err := os.ReadFile("../docs/gcp-dispatch-inputs.md")
	require.NoError(t, err)
	text := string(readme)
	const replicas, pods = 2, 5
	bridgeReleaseConnections := map[string]int{"64.4.0": 144, "65.7.0": 145, "65.8.0": 145, "65.9.0": 145, "66.1.0": 144}
	const today = 800 - 171 - postgresReservedConnections
	perProcess := max(store.ConnectionsPerProcess, slices.Max(slices.Collect(maps.Values(bridgeReleaseConnections))))

	block := regexp.MustCompile("(?s)```yaml\n(connectionBudget:\n.*?)```").FindStringSubmatch(text)
	require.NotNil(t, block, "infra/docs/gcp-dispatch-inputs.md has no ```yaml block of connectionBudget")
	var parsed struct {
		ConnectionBudget struct {
			MaxConnections int            `yaml:"maxConnections"`
			OtherDatabases int            `yaml:"otherDatabases"`
			Roles          map[string]int `yaml:"roles"`
			OtherProcesses []struct {
				Kind        string `yaml:"kind"`
				Count       int    `yaml:"count"`
				Connections int    `yaml:"connections"`
			} `yaml:"otherProcesses"`
		} `yaml:"connectionBudget"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(block[1]), &parsed))
	b := parsed.ConnectionBudget
	server := b.Roles[dispatchServerRole]
	require.GreaterOrEqual(t, server, pods*perProcess, "the example must hold five processes of either this build or the compatible bridge")
	others := 0
	for _, p := range b.OtherProcesses {
		others += p.Count * p.Connections
	}
	require.Equal(t, 11, others, "the example includes the migration lock watch, the migration runs' shared-key sessions, the index builds that outlive their worker, versions and operator reads")
	require.Greater(t, server+others, today, "the example's account exceeds the original instance's available connections")
	budget := &DispatchConnectionBudgetArgs{MaxConnections: b.MaxConnections, OtherDatabases: b.OtherDatabases, Roles: b.Roles}
	for _, p := range b.OtherProcesses {
		budget.OtherProcesses = append(budget.OtherProcesses, DispatchProcessArgs{Kind: p.Kind, Count: p.Count, Connections: p.Connections})
	}
	settings := dispatchSettings{hostname: "dispatch", replicas: replicas}
	budgets, err := newDispatchConnectionBudget(budget, settings)
	require.NoError(t, err, "infra/docs/gcp-dispatch-inputs.md says the component accepts its block; it refuses it")
	got := budgets[settings.hostname]
	require.Equal(t, pods, got.processes, "the baseline's %d rolled replicas hold %d pods at one time", replicas, got.processes)

	require.Equal(t, server, got.budget, "the app pods render roles.server, %d", server)

	withJobs := *budget
	withJobs.MaxConnections += 2 * perProcess
	withJobs.Roles = maps.Clone(b.Roles)
	withJobs.Roles[dispatchServerRole] += 2 * perProcess
	settings.migrateStep = true
	budgets, err = newDispatchConnectionBudget(&withJobs, settings)
	require.NoError(t, err, "the example must accommodate both migrate Jobs at the larger current or bridge demand")
	got = budgets[settings.hostname]
	require.Equal(t, pods+2, got.processes, "infra/docs/gcp-dispatch-inputs.md says the two migrate Jobs are a sixth and a seventh process; the roll holds %d", got.processes)
	require.Equal(t, server+2*perProcess, got.budget)
	minimum := (pods + 2) * store.ConnectionsPerProcess
	withJobs.Roles[dispatchServerRole] = minimum - 1
	_, err = newDispatchConnectionBudget(&withJobs, settings)
	require.ErrorContains(t, err, fmt.Sprintf("raise roles.server to at least %d", minimum))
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
