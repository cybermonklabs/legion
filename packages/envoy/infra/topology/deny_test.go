//go:build unix

package topology_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// notificationFamilies are the protected families a create of ENVOY_NOTIFICATIONS captures: each
// of its added captures but the two keyed lanes, which no create carries.
var notificationFamilies = []string{
	"private.*.notifications.legion.*.wake",
	"notifications.envoy.agentinput.cut",
	"notifications.envoy.context.>",
	"notifications.envoy.retire.*",
	"notifications.envoy.fanout.owner.>",
	"notifications.envoy.authority.>",
	"notifications.envoy.deadletter.*.*",
	"notifications.envoy.deadletter.r.*.*",
	"notifications.envoy.catchup.visibility",
	"notifications.envoy.catchup.witness",
	"notifications.envoy.hold.barrier",
}

const (
	topologyKey = "UTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTT"
	otherKey    = "UOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOOO"
)

func denyFixture(users ...string) command.Fixture {
	users = append(users, command.GrantedUser("topology", topologyKey, natsgrant.Topology()))
	return command.Fixture{ConfigMaps: map[string]*command.FakeRecord{
		"envoy/envoy-topology-report": {},
		"envoy/envoy-nats-config":     {Data: map[string]string{"auth.conf": command.AuthConfOf(users...)}},
	}}
}

func barrierPublisher() string {
	return command.GrantedUser("edge-b", otherKey, natsgrant.Permissions{Publish: []string{"notifications.envoy.hold.barrier"}})
}

func denyInput(t *testing.T, hold string) {
	t.Helper()
	t.Setenv("ENVOY_TOPOLOGY_HOLD", hold)
	t.Setenv("ENVOY_TOPOLOGY_REPORT", "envoy/envoy-topology-report")
	t.Setenv("ENVOY_TOPOLOGY_AUTH_CONF", "envoy/envoy-nats-config")
	t.Setenv("ENVOY_TOPOLOGY_ACCOUNTS_BLOCK", "none")
}

func waitingFor(families string) string {
	return "waiting for the auth service: this release cannot read that it denies " + families
}

func familyLines(format string, families []string) []string {
	formatted := make([]string, len(families))
	for i, family := range families {
		formatted[i] = strings.ReplaceAll(format, "<family>", family)
	}
	return formatted
}

// Under the hold, before the stack's cut, apply makes nothing of ENVOY_NOTIFICATIONS, which the hub
// lacks, while its create captures protected families and no login level is known: it prints the
// stream owed to the auth service, naming each family, and its declared consumer owed to the
// topology Job, exits 0 without a wait, and records them owed and nothing refused. It does so
// whatever deny-check finds: with no fault to find, with a static user that deny-check refuses, and
// with an input unset that it refuses, and it reads neither the static users nor the layout's
// record. The breaks it catches are a protected capture made, a withheld stream that exits 1 or is
// recorded as refused, a wait on a clustered hub, and a judgment of deny-check's that changes apply.
func applyWithholdsProtectedCaptures(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	for _, row := range []struct {
		name    string
		fixture command.Fixture
		unset   string
	}{
		{"no fault to find", levelFixture(t, command.Levels{}), ""},
		{"a static user that can publish on one family", levelFixture(t, command.Levels{}, barrierPublisher()), ""},
		{"an unset layout input", levelFixture(t, command.Levels{}), "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK"},
	} {
		t.Run(row.name, func(t *testing.T) {
			denyInput(t, "reserved")
			if row.unset != "" {
				unsetenv(t, row.unset)
			}
			var stdout, stderr bytes.Buffer
			code := row.fixture.Command(testwait.Context(t), h.args("apply", fixtureMsgSizeArgs()...), &stdout, &stderr)
			require.Equal(t, 0, code, stderr.String())
			require.Empty(t, stderr.String())
			_, there := h.streamOf(t, topology.Stream)
			require.False(t, there, "apply made ENVOY_NOTIFICATIONS with its protected captures")
			require.Contains(t, stdout.String(), "left stream ENVOY_NOTIFICATIONS unmade: "+waitingFor(strings.Join(notificationFamilies, ", ")))
			require.Contains(t, lines(stdout.String()), "left consumer clickhouse-notifications on stream ENVOY_NOTIFICATIONS unmade: "+reconcile.ConsumerOfUnmadeStream)
			read := readRecordOf(t, row.fixture.ConfigMaps["envoy/envoy-topology-report"])
			require.Equal(t, "passed", read.result)
			require.Empty(t, read.refused)
			require.Equal(t, []map[string]string{
				{"store": "ENVOY_NOTIFICATIONS", "reason": "waiting for the auth service"},
				{"store": "ENVOY_NOTIFICATIONS", "consumer": "clickhouse-notifications", "reason": "topology job"},
			}, slices.DeleteFunc(read.owed, func(owed map[string]string) bool { return owed["store"] != topology.Stream || owed["field"] != "" }))
			require.Zero(t, row.fixture.ConfigMaps["envoy/envoy-nats-config"].Reads, "apply read the static users")
		})
	}
}

// deny-check reads what the topology Job's run would add and looks for a fault in each protected
// family it covers, without a write: it names each family with none as not judged, waiting for the
// auth service, and exits 0; a static user that can publish on one family refuses that family alone
// and exits 1; a hub's listener that lacks the families' denies is refused by name on each family
// its grant reaches, and on none with them; and an unset layout input refuses. Given the fixture
// max_msg_size, it names the families an apply given the same fixture withholds. A stream the hub
// holds without one of its captures adds that capture under off, and nothing under the hold,
// whatever the input. A pod input under which apply exits without acting adds nothing. The breaks
// it catches are a fault that exits 0, a wait that exits 1, a read of what the run adds that misses
// an update's capture, a deny-check that reads the rows other than its apply, and one that judges
// by none of the release's rows.
func denyCheckJudgesEachFamilyTheRunWouldCapture(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	denyInput(t, "reserved")
	watch := h.watchWrites(t)
	check := func(t *testing.T, fixture command.Fixture) (int, []string, []string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := fixture.Command(testwait.Context(t), h.args("deny-check", fixtureMsgSizeArgs()...), &stdout, &stderr)
		return code, lines(stdout.String()), lines(stderr.String())
	}
	waiting := familyLines("family <family> of stream ENVOY_NOTIFICATIONS: not judged: "+waitingFor("<family>"), notificationFamilies)
	const refused = "envoy-infra topology deny-check: family <family> of stream ENVOY_NOTIFICATIONS refused: "

	code, stdout, stderr := check(t, denyFixture())
	require.Equal(t, 0, code, stderr)
	require.Equal(t, waiting, stdout)
	require.Empty(t, stderr)

	t.Run("a static user that can publish on one family", func(t *testing.T) {
		code, stdout, stderr := check(t, denyFixture(barrierPublisher()))
		require.Equal(t, 1, code)
		require.Equal(t, slices.DeleteFunc(slices.Clone(waiting), func(line string) bool { return strings.Contains(line, "hold.barrier") }), stdout)
		require.Equal(t, familyLines(refused+"the static user edge-b, no writer of <family>, can publish on it", []string{"notifications.envoy.hold.barrier"}), stderr)
	})
	undenied := natsgrant.Listener("example-host")
	t.Run("a hub's listener without the families' denies", func(t *testing.T) {
		code, stdout, stderr := check(t, denyFixture(command.GrantedUser("gke", otherKey, undenied)))
		require.Equal(t, 1, code)
		last := len(notificationFamilies) - 1
		require.Equal(t, []string{waiting[0], waiting[last]}, stdout, "the grant publishes nothing under private. and denies the barrier itself")
		require.Equal(t, familyLines(refused+"the static user gke, no writer of <family>, can publish on it", notificationFamilies[1:last]), stderr)
	})
	t.Run("that listener with them", func(t *testing.T) {
		code, stdout, stderr := check(t, denyFixture(command.GrantedUser("gke", otherKey, natsgrant.FamilyDeny(undenied, natsgrant.FamilyGrantListener))))
		require.Equal(t, 0, code, stderr)
		require.Equal(t, waiting, stdout)
		require.Empty(t, stderr)
	})
	t.Run("neither the digest nor the no-block value", func(t *testing.T) {
		unsetenv(t, "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK")
		code, stdout, stderr := check(t, denyFixture())
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Equal(t, familyLines(refused+"the layout gate refuses: ENVOY_TOPOLOGY_ACCOUNTS_BLOCK is unset, so the run enables no capture", notificationFamilies), stderr)
	})
	t.Run("a pod input under which apply exits without acting", func(t *testing.T) {
		unsetenv(t, "ENVOY_TOPOLOGY_CUT_STATE")
		code, stdout, stderr := check(t, denyFixture())
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"the topology Job exits without acting, so the run adds no capture: the pod input passes no switch value, stand-up value or cut state, so its render predates them"}, stdout)
		require.Empty(t, stderr)
	})
	require.Empty(t, watch.take(t), "deny-check sent a write")

	t.Run("the families a fixture apply withholds", func(t *testing.T) {
		var applied, stderr bytes.Buffer
		require.Equal(t, 0, denyFixture().Command(testwait.Context(t), h.args("apply", fixtureMsgSizeArgs()...), &applied, &stderr), stderr.String())
		var withheld []string
		for _, line := range lines(applied.String()) {
			if families, ok := strings.CutPrefix(line, "left stream ENVOY_NOTIFICATIONS unmade: "+waitingFor("")); ok {
				withheld = strings.Split(families, ", ")
			}
		}
		require.NotEmpty(t, withheld, applied.String())
		code, stdout, _ := check(t, denyFixture())
		require.Equal(t, 0, code)
		judged := make([]string, 0, len(stdout))
		for _, line := range stdout {
			family, _, _ := strings.Cut(strings.TrimPrefix(line, "family "), " of stream ENVOY_NOTIFICATIONS: not judged")
			judged = append(judged, family)
		}
		require.Equal(t, withheld, judged, "deny-check given the fixture names the families the fixture apply withholds")
	})

	h.makeReserved(t, rowOf(t, topology.Stream))
	h.update(t, topology.Stream, func(config *nats.StreamConfig) {
		config.Subjects = slices.DeleteFunc(config.Subjects, func(subject string) bool { return subject == "notifications.envoy.hold.barrier" })
	})
	watch.take(t)
	t.Run("a stream the hub holds without a capture, under the hold", func(t *testing.T) {
		unsetenv(t, "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK")
		code, stdout, stderr := check(t, denyFixture())
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"the run adds no capture of a protected family"}, stdout)
		require.Empty(t, stderr)
	})
	t.Run("a stream the hub holds without a capture, under off", func(t *testing.T) {
		t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
		code, stdout, stderr := check(t, denyFixture())
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"family notifications.envoy.hold.barrier of stream ENVOY_NOTIFICATIONS: not judged: " + waitingFor("notifications.envoy.hold.barrier")}, stdout)
		require.Empty(t, stderr)
		code, stdout, stderr = check(t, denyFixture(barrierPublisher()))
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Equal(t, familyLines(refused+"the static user edge-b, no writer of <family>, can publish on it", []string{"notifications.envoy.hold.barrier"}), stderr)
	})
	require.Empty(t, watch.take(t), "deny-check sent a write")
}
