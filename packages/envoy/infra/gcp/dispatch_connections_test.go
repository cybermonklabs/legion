package gcp

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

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

// infra/README.md's production baseline for connectionBudget states roles.server as 5 times
// dispatchConnectionsPerPod, and 6 times with migrateStep, says that account passes today's
// instance budget of 632, gives a block the component accepts, and names what the app pods then
// render. Each holds against this build's constant: a pool that grows changes
// dispatchConnectionsPerPod (TestDispatchConnectionsPerPodIsTheServers), and the README's block
// and sentences, written by hand, would otherwise go on stating the old account. The block is run
// through newDispatchConnectionBudget at the baseline's 2 rolled replicas, and again with the
// migrate Job and roles.server and maxConnections one dispatchConnectionsPerPod higher, where a
// roles.server one connection lower is refused, so a block whose account does not fit its own
// instance fails here too.
func TestTheREADMEsConnectionBaselineIsThisBuilds(t *testing.T) {
	t.Parallel()
	readme, err := os.ReadFile("../README.md")
	require.NoError(t, err)
	text := string(readme)
	const replicas, pods = 2, 5
	// today is the instance budget the README computes from production's max_connections 800,
	// otherDatabases 165 and PostgreSQL's 3.
	const today = 800 - 165 - postgresReservedConnections
	server := pods * dispatchConnectionsPerPod

	for _, sentence := range []string{
		"`roles.server` is 5 times `dispatchConnectionsPerPod`: raise it with that constant.",
		fmt.Sprintf("The instance's budget is 800 less 165 less 3, %d.", today),
		fmt.Sprintf("the account holds 5 × `dispatchConnectionsPerPod` + 4, which this build's constant puts above %d", today),
		fmt.Sprintf("This account assumes `migrateStep` off: with it on, the migrate Job is a sixth process, `roles.server` is 6 times `dispatchConnectionsPerPod`, %d in this build, the account and the `maxConnections` that covers it each grow by one `dispatchConnectionsPerPod`, and the app pods and the migrate Job render `DISPATCH_CONNECTION_PROCESSES=6`.", 6*dispatchConnectionsPerPod),
		"the app pods render `roles.server` as `DISPATCH_CONNECTION_BUDGET`, and `DISPATCH_CONNECTION_PROCESSES=5`.",
		"while the `leases` pool stays at its entry's lease callers, its floor;",
	} {
		require.True(t, strings.Contains(text, sentence), "infra/README.md's connection baseline no longer says: %s", sentence)
	}
	// A pool's size is named by its constant, never written as a number that the next pool change
	// leaves stale: the baseline states no "pool's <n>".
	require.False(t, regexp.MustCompile("pool's [0-9]").MatchString(text), "infra/README.md states a pool's size as a number; name its constant")

	block := regexp.MustCompile("(?s)```yaml\n(connectionBudget:\n.*?)```").FindStringSubmatch(text)
	require.NotNil(t, block, "infra/README.md has no ```yaml block of connectionBudget")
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
	require.Equal(t, server, b.Roles[dispatchServerRole], "infra/README.md's block sets roles.server %d; this build's pods need %d", b.Roles[dispatchServerRole], server)
	others := 0
	for _, p := range b.OtherProcesses {
		others += p.Count * p.Connections
	}
	require.Equal(t, 4, others, "infra/README.md's block declares %d other connections; its sentence says 4", others)
	require.Greater(t, server+others, today, "infra/README.md says 5 × dispatchConnectionsPerPod + 4 passes %d; at this build's %d it is %d", today, dispatchConnectionsPerPod, server+others)
	budget := &DispatchConnectionBudgetArgs{MaxConnections: b.MaxConnections, OtherDatabases: b.OtherDatabases, Roles: b.Roles}
	for _, p := range b.OtherProcesses {
		budget.OtherProcesses = append(budget.OtherProcesses, DispatchProcessArgs{Kind: p.Kind, Count: p.Count, Connections: p.Connections})
	}
	settings := dispatchSettings{hostname: "dispatch", replicas: replicas}
	budgets, err := newDispatchConnectionBudget(budget, settings)
	require.NoError(t, err, "infra/README.md says the component accepts its block; it refuses it")
	got := budgets[settings.hostname]
	require.Equal(t, pods, got.processes, "the baseline's %d rolled replicas hold %d pods at one time", replicas, got.processes)

	require.Equal(t, server, got.budget, "the app pods render roles.server, %d", server)

	// The migrateStep sentence: the same block with roles.server and maxConnections each one
	// dispatchConnectionsPerPod higher holds the migrate Job as a sixth process, and a roles.server
	// one connection lower is refused, naming 6 × dispatchConnectionsPerPod as the least that fits.
	withJob := *budget
	withJob.MaxConnections += dispatchConnectionsPerPod
	withJob.Roles = maps.Clone(b.Roles)
	withJob.Roles[dispatchServerRole] += dispatchConnectionsPerPod
	settings.migrateJobConnections = dispatchConnectionsPerPod
	budgets, err = newDispatchConnectionBudget(&withJob, settings)
	require.NoError(t, err, "infra/README.md says its block, with roles.server and maxConnections each one dispatchConnectionsPerPod higher, holds the migrate Job; it is refused")
	got = budgets[settings.hostname]
	require.Equal(t, pods+1, got.processes, "infra/README.md says the migrate Job is a sixth process; the roll holds %d", got.processes)
	withJob.Roles[dispatchServerRole]--
	_, err = newDispatchConnectionBudget(&withJob, settings)
	require.ErrorContains(t, err, fmt.Sprintf("raise roles.server to at least %d", 6*dispatchConnectionsPerPod), "infra/README.md says roles.server is 6 times dispatchConnectionsPerPod with the migrate Job")
}

func TestTheMigrateJobsConnectionsCountInTheBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		step bool
		want int
	}{
		{"off", false, 0},
		{"on", true, dispatchConnectionsPerPod},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, err := newDispatchSettings(&DispatchArgs{
				Hostname:           "example-dispatch",
				Region:             "us-central1",
				EnvoyImage:         "example.invalid/envoy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				CloudSqlProxyImage: "example.invalid/cloud-sql-proxy@sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
				NatsInCluster:      new(true),
				NatsUrl:            pulumi.String("nats://envoy-hub.envoy.svc.cluster.local:4222"),
				NatsSeedSecret:     pulumi.String("projects/example-project/secrets/example-nats-seed"),
				AllowedNamespaces:  []string{"envoy"},
				MigrateStep:        row.step,
			})
			require.NoError(t, err)
			require.Equal(t, row.want, s.migrateJobConnections)
		})
	}
}
