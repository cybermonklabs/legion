package gcp

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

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

	for _, word := range []string{"api", "rooms", "worker", "api,rooms", "api,worker", "rooms,worker", "all", "codegraph-bases"} {
		mask, err := roles.Parse(word)
		require.NoError(t, err)
		require.Equal(t, store.LeaseCallersFor(mask), leaseCallersFor(mask), word)
		require.Equal(t, store.ConnectionsFor(mask, store.PoolSizes{}), dispatchRoleDemand(mask, nil), word)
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
// size, set or not, as envoy-dispatch does: a worker entry that sets shared to 16 opens the 107
// connections it opened before the builds had a pool of their own. The control is a demand that
// keeps a set size as set, 113.
func TestAWorkerEntrysSharedSizeHoldsTheBackgroundIndexBuildsPool(t *testing.T) {
	t.Parallel()
	require.Equal(t, 107, dispatchRoleDemand(roles.Of(roles.Worker), &DispatchPoolSizesArgs{Shared: pulumi.IntRef(16)}))
}

func TestTheREADMEsConnectionBaselineIsThisBuilds(t *testing.T) {
	t.Parallel()
	readme, err := os.ReadFile("../docs/gcp-dispatch-inputs.md")
	require.NoError(t, err)
	text := string(readme)
	const replicas, pods = 2, 5
	const today = 800 - 165 - postgresReservedConnections
	server := pods * dispatchConnectionsPerPod

	for _, sentence := range []string{
		"`roles.server` is 5 times `dispatchConnectionsPerPod`: raise it with that constant.",
		fmt.Sprintf("The instance's budget is 800 less 165 less 3, %d.", today),
		fmt.Sprintf("the account holds 5 × `dispatchConnectionsPerPod` + 7, which this build's constant puts above %d", today),
		fmt.Sprintf("This account assumes `migrateStep` off: with it on, the two migrate Jobs are a sixth and a seventh process, `roles.server` is 7 times `dispatchConnectionsPerPod`, %d in this build, the account and the `maxConnections` that covers it each grow by two `dispatchConnectionsPerPod`, and the app pods and the migrate Job render `DISPATCH_CONNECTION_PROCESSES=7`.", 7*dispatchConnectionsPerPod),
		"the app pods render `roles.server` as `DISPATCH_CONNECTION_BUDGET`, and `DISPATCH_CONNECTION_PROCESSES=5`.",
		"while the `leases` pool stays at its entry's lease callers, its floor;",
	} {
		require.True(t, strings.Contains(text, sentence), "infra/docs/gcp-dispatch-inputs.md's connection baseline no longer says: %s", sentence)
	}
	require.False(t, regexp.MustCompile("pool's [0-9]").MatchString(text), "infra/docs/gcp-dispatch-inputs.md states a pool's size as a number; name its constant")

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
	require.Equal(t, server, b.Roles[dispatchServerRole], "infra/docs/gcp-dispatch-inputs.md's block sets roles.server %d; this build's pods need %d", b.Roles[dispatchServerRole], server)
	others := 0
	for _, p := range b.OtherProcesses {
		others += p.Count * p.Connections
	}
	require.Equal(t, 7, others, "infra/docs/gcp-dispatch-inputs.md's block declares %d other connections; its sentence says 7", others)
	require.Greater(t, server+others, today, "infra/docs/gcp-dispatch-inputs.md says 5 × dispatchConnectionsPerPod + 7 passes %d; at this build's %d it is %d", today, dispatchConnectionsPerPod, server+others)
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
	withJobs.MaxConnections += 2 * dispatchConnectionsPerPod
	withJobs.Roles = maps.Clone(b.Roles)
	withJobs.Roles[dispatchServerRole] += 2 * dispatchConnectionsPerPod
	settings.migrateStep = true
	budgets, err = newDispatchConnectionBudget(&withJobs, settings)
	require.NoError(t, err, "infra/docs/gcp-dispatch-inputs.md says its block, with roles.server and maxConnections each two dispatchConnectionsPerPod higher, holds the two migrate Jobs; it is refused")
	got = budgets[settings.hostname]
	require.Equal(t, pods+2, got.processes, "infra/docs/gcp-dispatch-inputs.md says the two migrate Jobs are a sixth and a seventh process; the roll holds %d", got.processes)
	withJobs.Roles[dispatchServerRole]--
	_, err = newDispatchConnectionBudget(&withJobs, settings)
	require.ErrorContains(t, err, fmt.Sprintf("raise roles.server to at least %d", 7*dispatchConnectionsPerPod), "infra/docs/gcp-dispatch-inputs.md says roles.server is 7 times dispatchConnectionsPerPod with the migrate Jobs")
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
